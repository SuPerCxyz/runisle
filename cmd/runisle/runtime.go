package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"runisle/internal/platform"
	"runisle/internal/runtime"
)

func configureRuntime(ctx context.Context, service *platform.Service) error {
	if api := os.Getenv("RUNISLE_E2B_API_ORIGIN"); api != "" {
		if err := configureE2B(ctx, service, api); err != nil {
			return err
		}
	}
	socket, catalogFile := os.Getenv("RUNISLE_NATIVE_SOCKET"), os.Getenv("RUNISLE_NATIVE_CATALOG_FILE")
	if socket != "" && catalogFile != "" {
		return errors.New("configure native runtimes using either RUNISLE_NATIVE_SOCKET or RUNISLE_NATIVE_CATALOG_FILE")
	}
	if catalogFile != "" {
		contents, err := readSecretFile("RUNISLE_NATIVE_CATALOG", catalogFile, 64<<10)
		if err != nil {
			return err
		}
		var catalog []nativeRuntimeEntry
		decoder := json.NewDecoder(strings.NewReader(contents))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&catalog); err != nil || len(catalog) == 0 || len(catalog) > 64 ||
			!errors.Is(decoder.Decode(new(any)), io.EOF) {
			return errors.New("RUNISLE_NATIVE_CATALOG_FILE must contain one array of up to 64 Native runtime entries")
		}
		for i, entry := range catalog {
			if entry.GuestAgentSHA256 == "" {
				return fmt.Errorf("Native runtime entry %d requires a Guest Agent digest", i+1)
			}
			if err := configureNative(ctx, service, entry); err != nil {
				return fmt.Errorf("configure Native runtime entry %d: %w", i+1, err)
			}
		}
	}
	if socket != "" {
		return configureNative(ctx, service, nativeRuntimeEntry{Socket: socket,
			TenantID: os.Getenv("RUNISLE_NATIVE_TENANT"), InstanceID: os.Getenv("RUNISLE_NATIVE_INSTANCE"),
			TemplateRevision: os.Getenv("RUNISLE_NATIVE_TEMPLATE_REVISION"), GuestAgentSHA256: os.Getenv("RUNISLE_NATIVE_GUEST_AGENT_SHA256"),
			PlaywrightPolicy: os.Getenv("RUNISLE_NATIVE_PLAYWRIGHT_POLICY_ID")})
	}
	return nil
}

type nativeRuntimeEntry struct {
	Socket           string `json:"socket"`
	TenantID         string `json:"tenant_id"`
	InstanceID       string `json:"runtime_instance_id"`
	TemplateRevision string `json:"template_revision_id"`
	GuestAgentSHA256 string `json:"guest_agent_sha256"`
	PlaywrightPolicy string `json:"playwright_policy_id,omitempty"`
}

func nativeLegacyAgents() (guest, output []string, err error) {
	guest, err = runtime.ParseLegacyAgentDigests("RUNISLE_NATIVE_LEGACY_AGENT_SHA256", os.Getenv("RUNISLE_NATIVE_LEGACY_AGENT_SHA256"))
	if err != nil {
		return nil, nil, err
	}
	output, err = runtime.ParseLegacyAgentDigests("RUNISLE_NATIVE_LEGACY_OUTPUT_AGENT_SHA256", os.Getenv("RUNISLE_NATIVE_LEGACY_OUTPUT_AGENT_SHA256"))
	if err != nil {
		return nil, nil, err
	}
	return guest, output, nil
}

func configureNative(ctx context.Context, service *platform.Service, entry nativeRuntimeEntry) error {
	legacyGuest, legacyOutput, err := nativeLegacyAgents()
	if err != nil {
		return err
	}
	provider, info, err := runtime.NewNativeClient(ctx, entry.Socket)
	if err != nil {
		known, lookupErr := service.KnownNativeHostDescription(ctx, entry.TenantID, entry.InstanceID, entry.TemplateRevision)
		if lookupErr != nil {
			return err
		}
		provider, lookupErr = runtime.NewKnownNativeClient(entry.Socket, known)
		if lookupErr != nil {
			return lookupErr
		}
		info = known
	}
	var artifact platform.PinnedEnvironmentArtifact
	if digest := entry.GuestAgentSHA256; digest != "" {
		artifact = platform.PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: "sha256:" + info.KernelSHA256,
			RootFSDigest: "sha256:" + info.RootFSSHA256, GuestAgentDigest: "sha256:" + digest,
			FirecrackerVersion: runtime.NativeFirecrackerVersion}
	}
	return service.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: entry.TenantID, InstanceID: entry.InstanceID,
		TemplateRevisionID: entry.TemplateRevision, BuildRef: info.BuildRef, BuildMarkerSHA256: info.MarkerSHA256,
		Provider: provider, CatalogArtifact: artifact, OutputAgentSHA256: os.Getenv("RUNISLE_OUTPUT_AGENT_SHA256"),
		LegacyGuestAgentSHA256: legacyGuest, LegacyOutputAgentSHA256: legacyOutput, NativePlaywrightPolicy: entry.PlaywrightPolicy})
}

func configureE2B(ctx context.Context, service *platform.Service, api string) error {
	key, err := readSecretFile("RUNISLE_E2B_API_KEY", os.Getenv("RUNISLE_E2B_API_KEY_FILE"), 4096)
	if err != nil {
		return err
	}
	provider, err := runtime.NewE2B(runtime.E2BConfig{
		APIOrigin: api, ProxyOrigin: os.Getenv("RUNISLE_E2B_PROXY_ORIGIN"),
		APIKey: key, GuestUser: os.Getenv("RUNISLE_E2B_GUEST_USER"), TeamID: os.Getenv("RUNISLE_E2B_TEAM_ID"),
		WorkspaceHelperSHA256: os.Getenv("RUNISLE_E2B_WORKSPACE_HELPER_SHA256"),
	})
	if err != nil {
		return err
	}
	return service.ConfigureRuntime(ctx, platform.RuntimeBinding{
		TenantID: os.Getenv("RUNISLE_E2B_TENANT"), InstanceID: os.Getenv("RUNISLE_E2B_INSTANCE"),
		TemplateRevisionID: os.Getenv("RUNISLE_E2B_TEMPLATE_REVISION"), BuildRef: os.Getenv("RUNISLE_E2B_BUILD_REF"),
		BuildMarkerSHA256: os.Getenv("RUNISLE_E2B_BUILD_MARKER_SHA256"), Provider: provider,
	})
}

func configureImageBuilders(ctx context.Context, s *platform.Service) error {
	file := os.Getenv("RUNISLE_IMAGE_BUILDERS_FILE")
	if file == "" {
		return nil
	}
	raw, err := readSecretFile("RUNISLE_IMAGE_BUILDERS", file, 128<<10)
	if err != nil {
		return err
	}
	var slots []platform.ImageBuilder
	d := json.NewDecoder(strings.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&slots) != nil || !errors.Is(d.Decode(new(any)), io.EOF) {
		return errors.New("invalid image builder deployment file")
	}
	return s.ConfigureImageBuilders(ctx, slots)
}
