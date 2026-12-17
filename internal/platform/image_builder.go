package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
)

// Only deployment files can introduce a recipe or bind a private socket.
// The recipe is also the immutable evidence returned by the read API.
type ImageRecipe struct {
	ID           string `json:"recipe_artifact_id"`
	Tenant       string `json:"tenant_id"`
	Runtime      string `json:"runtime_instance_id"`
	Kind         string `json:"provider_kind"`
	License      string `json:"license"`
	Builder      string `json:"builder_sha256"`
	Guest        string `json:"guest_binary_sha256"`
	BaseTemplate string `json:"base_template_revision_id,omitempty"`
	BaseBuild    string `json:"base_build_ref,omitempty"`
	Kernel       string `json:"kernel_sha256,omitempty"`
	Busybox      string `json:"busybox_sha256,omitempty"`
	Host         string `json:"native_host_sha256,omitempty"`
}

type ImageRecipeSummary struct {
	ImageRecipe
	Digest string `json:"recipe_sha256"`
}

type ImageBuilder struct {
	Recipe     ImageRecipe `json:"recipe"`
	Socket     string      `json:"builder_socket"`
	HostSocket string      `json:"native_socket,omitempty"`
	digest     string
}

type imageReceipt struct {
	State    string `json:"state"`
	ID       string `json:"image_build_id"`
	Digest   string `json:"recipe_sha256"`
	BuildRef string `json:"build_ref"`
	RootFS   string `json:"rootfs_sha256"`
	Marker   string `json:"marker_sha256"`
}

func (r ImageRecipe) hash() string {
	digest, _ := contentDigest([]string{"runisle/image-builder/1", r.ID, r.Tenant, r.Runtime, r.Kind, r.License, r.Builder, r.Guest, r.BaseTemplate, r.BaseBuild, r.Kernel, r.Busybox, r.Host})
	return digest
}

func (r ImageRecipe) valid() bool {
	if !ValidID(r.ID) || !ValidID(r.Tenant) || !ValidID(r.Runtime) || !ValidID(r.License) || !digestPattern.MatchString(r.Guest) || !digestPattern.MatchString(r.Builder) {
		return false
	}
	switch r.Kind {
	case runtime.NativeKind:
		return digestPattern.MatchString(r.Kernel) && digestPattern.MatchString(r.Busybox) && digestPattern.MatchString(r.Host) && r.BaseBuild == "" && r.BaseTemplate == ""
	case runtime.E2BKind:
		return ValidID(r.BaseTemplate) && runtime.ValidBuildRef(r.BaseBuild) && r.Kernel == "" && r.Busybox == "" && r.Host == ""
	}
	return false
}

func (r ImageRecipe) marker() string {
	raw := []byte("runisle/native-build/1 " + r.hash() + "\n")
	if r.Kind == runtime.E2BKind {
		data, _ := json.Marshal(map[string]string{"base_build": r.BaseBuild, "workspace_helper_sha256": r.Guest})
		raw = append(data, '\n')
	}
	digest := sha256.Sum256(raw)
	return hex.EncodeToString(digest[:])
}

func (s *Service) ConfigureImageBuilders(ctx context.Context, slots []ImageBuilder) error {
	if len(slots) == 0 || len(slots) > 64 || len(s.imageBuilders) != 0 {
		return errors.New("expected 1..64 fixed image builders at startup")
	}
	socketOK := func(p string) bool {
		return filepath.IsAbs(p) && filepath.Clean(p) == p && len(p) < 108 && !strings.ContainsAny(p, "\x00\r\n")
	}
	sockets, ids, native := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for i := range slots {
		slot := &slots[i]
		r := slot.Recipe
		if !r.valid() || !socketOK(slot.Socket) || sockets[slot.Socket] || ids[r.Tenant+"/"+r.ID] {
			return errors.New("invalid or duplicate approved image recipe")
		}
		slot.digest = r.hash()
		sockets[slot.Socket], ids[r.Tenant+"/"+r.ID] = true, true
		if r.Kind == runtime.NativeKind {
			if native[r.Runtime] || !socketOK(slot.HostSocket) || sockets[slot.HostSocket] {
				return errors.New("Native image builds require a dedicated runtime instance and Host socket")
			}
			native[r.Runtime], sockets[slot.HostSocket] = true, true
		} else if slot.HostSocket != "" {
			return errors.New("an E2B recipe cannot own a Native Host socket")
		}
	}
	s.imageBuilders = slices.Clone(slots)
	return s.refreshImageBuilds(ctx)
}

func (s *Service) imageBuilder(tenant, recipe string) *ImageBuilder {
	for i := range s.imageBuilders {
		slot := &s.imageBuilders[i]
		if slot.Recipe.Tenant == tenant && slot.Recipe.ID == recipe {
			return slot
		}
	}
	return nil
}

func (s *Service) ListImageRecipes(ctx context.Context, actor Actor) ([]ImageRecipeSummary, error) {
	return readAccessDirectory(ctx, s, actor, func(pgx.Tx) ([]ImageRecipeSummary, error) {
		items := []ImageRecipeSummary{}
		for _, slot := range s.imageBuilders {
			if slot.Recipe.Tenant == actor.TenantID {
				items = append(items, ImageRecipeSummary{slot.Recipe, slot.digest})
			}
		}
		return items, nil
	})
}

// A small fixed request, no filenames, commands, bearer credentials or other
// user-provided strings ever cross this local transport.
func (slot *ImageBuilder) request(ctx context.Context, action, id string) (imageReceipt, error) {
	var answer imageReceipt
	bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := (&net.Dialer{}).DialContext(bounded, "unix", slot.Socket)
	if err != nil {
		return answer, err
	}
	defer conn.Close()
	if !runtime.TrustedImageBuilder(conn) {
		return answer, errors.New("unexpected isolated image builder identity")
	}
	deadline, _ := bounded.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return answer, err
	}
	if err := json.NewEncoder(conn).Encode(map[string]string{"action": action, "image_build_id": id, "recipe_sha256": slot.digest}); err != nil {
		return answer, err
	}
	data, err := io.ReadAll(io.LimitReader(conn, 4097))
	if err != nil || len(data) > 4096 {
		return answer, errors.New("invalid builder response")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if d.Decode(&answer) != nil || !errors.Is(d.Decode(new(any)), io.EOF) || answer.ID != id || answer.Digest != slot.digest ||
		!slices.Contains([]string{"ready", "building", "failed", "interrupted", "timed_out", "complete", "cancelled", "busy", "unknown"}, answer.State) ||
		action == "check" && answer.State != "ready" {
		return imageReceipt{}, errors.New("unverified builder response")
	}
	return answer, nil
}

func providerMatchesRecipe(provider runtime.Provider, r ImageRecipe) bool {
	p, ok := provider.(interface{ MatchesWorkspaceImage(string) bool })
	return ok && p.MatchesWorkspaceImage(r.Guest)
}

// The builder cannot choose an API endpoint, Host socket, team or user.
// Every candidate is matched to the same operator-pinned manager on restart.
func (s *Service) candidateBinding(ctx context.Context, slot *ImageBuilder, receipt imageReceipt, revision string) (RuntimeBinding, error) {
	r := slot.Recipe
	b := RuntimeBinding{managedImage: true, TenantID: r.Tenant, InstanceID: r.Runtime, TemplateRevisionID: revision, BuildMarkerSHA256: r.marker()}
	invalid := conflicts("ARTIFACT_DIFFERENT", "The isolated build receipt does not match its pinned assets or deployment.")
	if receipt.State != "complete" || receipt.Marker != b.BuildMarkerSHA256 || receipt.Digest != slot.digest {
		return b, invalid
	}
	if r.Kind == runtime.E2BKind {
		base := s.configuredRuntime(r.Tenant, r.Runtime, r.BaseTemplate)
		if base == nil || base.Provider.Kind() != runtime.E2BKind || base.BuildRef != r.BaseBuild || !providerMatchesRecipe(base.Provider, r) ||
			!runtime.ValidBuildRef(receipt.BuildRef) || receipt.BuildRef == r.BaseBuild || receipt.RootFS != "" {
			return b, invalid
		}
		b.Provider, b.BuildRef = base.Provider, receipt.BuildRef
	} else {
		if !digestPattern.MatchString(receipt.RootFS) || receipt.BuildRef != "" {
			return b, invalid
		}
		provider, info, err := runtime.NewNativeClient(ctx, slot.HostSocket)
		if err != nil && revision != "" {
			known, lookupErr := s.KnownNativeHostDescription(ctx, r.Tenant, r.Runtime, revision)
			if lookupErr == nil {
				info = known
				provider, err = runtime.NewKnownNativeClient(slot.HostSocket, known)
			}
		}
		if err != nil {
			return b, Unsupported("The dedicated Native Host is unavailable.")
		}
		if info.KernelSHA256 != r.Kernel || info.RootFSSHA256 != receipt.RootFS || info.MarkerSHA256 != receipt.Marker {
			return b, invalid
		}
		b.Provider, b.BuildRef = provider, info.BuildRef
		b.CatalogArtifact = PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: "sha256:" + r.Kernel, RootFSDigest: "sha256:" + receipt.RootFS,
			GuestAgentDigest: "sha256:" + r.Guest, FirecrackerVersion: runtime.NativeFirecrackerVersion}
	}
	return b, nil
}

// Register independently verified builds without replacing the deployment's
// default binding. An E2B manager may run multiple pinned builds in one team.
func (s *Service) attachImageBuild(b RuntimeBinding) error {
	s.runtimeConfigMu.Lock()
	defer s.runtimeConfigMu.Unlock()
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	for _, old := range s.runtimes {
		sameManager := old.Provider.Kind() == b.Provider.Kind() && old.Provider.Fingerprint() == b.Provider.Fingerprint()
		sameTenant := old.TenantID == b.TenantID
		if sameTenant && old.TemplateRevisionID == b.TemplateRevisionID {
			if sameManager && old.InstanceID == b.InstanceID && old.BuildRef == b.BuildRef && old.BuildMarkerSHA256 == b.BuildMarkerSHA256 {
				return nil
			}
			return conflicts("ARTIFACT_DIFFERENT", "The build activation would replace another template.")
		}
		if old.InstanceID == b.InstanceID || sameManager {
			if !sameTenant || !sameManager || old.InstanceID != b.InstanceID || b.Provider.Kind() != runtime.E2BKind {
				return conflicts("RUNTIME_OWNER_MISMATCH", "The deployment slot is already owned by another manager.")
			}
		}
	}
	s.runtimes = append(s.runtimes, b)
	return nil
}

func (s *Service) refreshImageBuilds(ctx context.Context) error {
	if len(s.imageBuilders) == 0 {
		return nil
	}
	for i := range s.imageBuilders {
		slot := &s.imageBuilders[i]
		r := slot.Recipe
		var receipt imageReceipt
		var revision string
		err := s.pool.QueryRow(ctx, `SELECT result_template_revision_id,candidate FROM image_builds
      WHERE tenant_id=$1 AND runtime_instance_id=$2 AND recipe_sha256=$3 AND state='succeeded'`, r.Tenant, r.Runtime, slot.digest).Scan(&revision, &receipt)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		if existing := s.configuredRuntime(r.Tenant, r.Runtime, revision); existing != nil {
			continue
		}
		b, err := s.candidateBinding(ctx, slot, receipt, revision)
		if err != nil {
			continue
		}
		image, err := readEnvironmentImage(ctx, s.pool, Actor{TenantID: r.Tenant}, "", revision)
		if err != nil {
			return err
		}
		if runtimeImageMatches(&b, image) {
			if err := s.attachImageBuild(b); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *Service) requireImageBinding(ctx context.Context, tenant string, image environmentImageRecord) error {
	binding := s.configuredRuntime(tenant, valueOrEmpty(image.Runtime), image.Revision)
	if !runtimeImageMatches(binding, image) {
		return Unsupported("This verified template is not launchable by this deployment. Restore its pinned runtime or choose an active revision.")
	}
	probe, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if binding.Provider.VerifyScope(probe) != nil {
		return Unsupported("The pinned runtime manager could not verify its deployment.")
	}
	return nil
}

func (s *Service) WatchImageBuilds(ctx context.Context) func() {
	if len(s.imageBuilders) == 0 {
		return func() {}
	}
	watch, stop := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(3 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-watch.Done():
				return
			case <-ticker.C:
				query, cancel := context.WithTimeout(watch, 10*time.Second)
				if err := s.refreshImageBuilds(query); err != nil && watch.Err() == nil {
					s.log.Warn("verified image refresh deferred")
				}
				cancel()
			}
		}
	}()
	return func() { stop(); <-done }
}
func (s *Service) HasImageBuilder(actor Actor) bool {
	return slices.ContainsFunc(s.imageBuilders, func(b ImageBuilder) bool { return actor.TenantID == b.Recipe.Tenant })
}
