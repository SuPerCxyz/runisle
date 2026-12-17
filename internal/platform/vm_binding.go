package platform

import (
	"context"
	"github.com/jackc/pgx/v5"
	"path"
	"runisle/internal/runtime"
	"slices"
	"strings"
	"time"
)

func (v vmRow) sameImage(r runtime.ImageReceipt) bool {
	old := v.receipt
	return old != nil && old.BuildRef == r.BuildRef && old.MarkerSHA256 == r.MarkerSHA256 && old.GuestAgentSHA256 == r.GuestAgentSHA256 && old.KernelSHA256 == r.KernelSHA256 && old.RootFSSHA256 == r.RootFSSHA256 && old.SizeBytes == r.SizeBytes && old.KernelSizeBytes == r.KernelSizeBytes && old.GuestKernel == r.GuestKernel
}
func (v vmRow) binding(cfg RuntimeBinding) RuntimeBinding {
	r := v.receipt
	cfg.hostTemplate, cfg.hostBuild = cfg.TemplateRevisionID, cfg.BuildRef
	cfg.TemplateRevisionID = v.ID
	cfg.BuildRef = r.BuildRef
	cfg.BuildMarkerSHA256 = r.MarkerSHA256
	cfg.managedImage = true
	cfg.vmBytes = r.SizeBytes + r.KernelSizeBytes
	cfg.CatalogArtifact = PinnedEnvironmentArtifact{Kind: "firecracker", KernelDigest: "sha256:" + r.KernelSHA256, RootFSDigest: "sha256:" + r.RootFSSHA256, GuestAgentDigest: "sha256:" + r.GuestAgentSHA256, FirecrackerVersion: runtime.NativeFirecrackerVersion}
	return cfg
}

type vmBindingKey struct{ tenant, revision string }

// A receipt identifies an immutable disk. Its presence never grants access.
// Publication, expiry, tenant and project authorization are checked in the
// caller's current transaction, including when this binding was already known.
func (s *Service) ensureVMBinding(ctx context.Context, q queryRows, tenant, id string) error {
	if !strings.HasPrefix(id, "vmimg_") || s.vmStore == "" || s.configuredRuntime(tenant, "", id) != nil {
		return nil
	}
	return s.loadVMBindings(ctx, q, tenant, id)
}

func (s *Service) syncVMImages(ctx context.Context) error {
	return s.loadVMBindings(ctx, s.pool, "", "")
}

// Load a missing binding from committed receipts without borrowing a second
// pool connection. Polls merge identities so a concurrent older snapshot cannot
// erase an on-demand lookup. Disabled revisions still own existing guests.
func (s *Service) loadVMBindings(ctx context.Context, q queryRows, tenant, id string) error {
	rows, err := q.Query(ctx, `SELECT v.tenant_id,v.id,v.document,v.receipt,i.provider_identity,i.artifact
 FROM vm_image_revisions v JOIN environment_images i ON i.tenant_id=v.tenant_id AND i.template_revision_id=v.id
 WHERE v.receipt IS NOT NULL AND v.state NOT IN ('deleted','deleting','delete_failed') AND ($2='' OR (v.tenant_id=$1 AND v.id=$2))
 AND i.runtime_instance_id=v.document->>'runtime_instance_id'
 AND i.build_ref=v.receipt->>'BuildRef' AND i.marker_sha256=v.receipt->>'MarkerSHA256'`, tenant, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	additions := make(map[vmBindingKey]RuntimeBinding)
	for rows.Next() {
		var v vmRow
		var fingerprint string
		var artifact PinnedEnvironmentArtifact
		if err = rows.Scan(&v.tenant, &v.ID, &v.VMImage, &v.receipt, &fingerprint, &artifact); err != nil {
			return err
		}
		cfg, e := s.vmRuntime(v.tenant, v.Instance)
		if e != nil || cfg.Provider.Fingerprint() != fingerprint || !v.matchesKernel(*cfg, *v.receipt) || !cfg.trustedImageAgent(v.receipt.GuestAgentSHA256) {
			continue
		}
		binding := v.binding(*cfg)
		if binding.CatalogArtifact == artifact {
			additions[vmBindingKey{v.tenant, v.ID}] = binding
		}
	}
	if err = rows.Err(); err != nil {
		return err
	}
	s.runtimeMu.Lock()
	defer s.runtimeMu.Unlock()
	if s.vmBindings == nil {
		s.vmBindings = make(map[vmBindingKey]RuntimeBinding)
	}
	for key, binding := range additions {
		s.vmBindings[key] = binding
	}
	return nil
}

func (s *Service) WatchVMImages(ctx context.Context) {
	if s.vmStore == "" {
		return
	}
	timer := time.NewTicker(2 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			_ = s.syncVMImages(ctx)
		}
	}
}

func (v *vmRow) recordProof(ctx context.Context, tx pgx.Tx, cfg RuntimeBinding, r runtime.ImageReceipt) error {
	if !v.validProof(cfg, r) {
		return conflicts("INVALID_PROOF", "The Host did not verify this revision.")
	}
	v.receipt = &r
	cfg = v.binding(cfg)
	if _, err := ensureRuntimeImage(ctx, tx, cfg); err != nil {
		return err
	}
	v.Platform = &EnvironmentPlatform{OS: "linux", Architecture: "amd64", Distribution: r.Distribution, DistributionVersion: r.DistributionVersion, Libc: r.Libc}
	v.Desktop, v.Browsers = imageDesktopToVM(r.Desktop), imageBrowsersToVM(r.Browsers)
	v.RootSHA = r.RootFSSHA256
	v.KernelSHA = r.KernelSHA256
	v.OmitChunkDigests()
	v.Size = r.SizeBytes
	v.ColdBoots = r.ColdBoots
	v.ProbeSHA = r.ProbeSHA256
	v.VerifiedAt = &r.VerifiedAt
	until := r.VerifiedAt.Add(environmentProbeTTL)
	v.ValidUntil = &until
	id := NewID("probe")
	details := map[string]string{"kernel": r.GuestKernel}
	measured := []measuredEnvironmentTool{}
	v.Tools = []VMTool{}
	var pair []selectedEnvironmentTool
	for _, tool := range r.MeasuredTools {
		if !validName(tool.Name, 64) || !validName(tool.Version, 128) || !path.IsAbs(tool.Executable) || path.Clean(tool.Executable) != tool.Executable {
			return Invalid("Invalid tool proof.")
		}
		item := selectedEnvironmentTool{Name: tool.Name, Version: tool.Version, Executable: tool.Executable, ProbeArtifact: id}
		measured = append(measured, measuredEnvironmentTool{item, tool.Default, r.ProbeSHA256, r.VerifiedAt})
		v.Tools = append(v.Tools, VMTool{tool.Name, tool.Version, tool.Executable, tool.Default})
		if tool.Name == "node" && tool.Executable == "/usr/bin/node" || tool.Name == "pnpm" && tool.Executable == "/usr/bin/pnpm" {
			pair = append(pair, item)
		}
	}
	if r.NodePNPM && len(pair) == 2 {
		digest, err := toolCombinationHash(pair)
		if err != nil {
			return err
		}
		details[combinationDetail+digest] = nodePackageProbe + "/" + r.ProbeSHA256
	}
	_, err := tx.Exec(ctx, `INSERT INTO environment_image_probes(factory_revision_id,outcome,tenant_id,template_revision_id,id,runtime_instance_id,provider_identity,build_ref,marker_sha256,platform,tools,details,observed_at,expires_at)
 VALUES($2,'verified',$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, v.tenant, v.ID, id, v.Instance, cfg.Provider.Fingerprint(), r.BuildRef, r.MarkerSHA256, v.Platform, measured, details, r.VerifiedAt, until)
	if err != nil {
		return err
	}
	v.State = "verified"
	v.reservation = v.Size + v.KernelSize
	v.ExpiresAt = nil
	v.cleanup = true
	return v.catalog(ctx, tx)
}
func (v vmRow) validProof(cfg RuntimeBinding, r runtime.ImageReceipt) bool {
	if v.receipt != nil && (!v.sameImage(r) || !r.VerifiedAt.After(v.receipt.VerifiedAt)) {
		return false
	}
	for _, hash := range []string{r.RootFSSHA256, r.MarkerSHA256, r.GuestAgentSHA256, r.KernelSHA256, r.ProbeSHA256} {
		if !digestPattern.MatchString(hash) {
			return false
		}
	}
	if !validVMDesktop(r.Desktop) || !validVMImageBrowsers(r.Browsers) {
		return false
	}
	return strings.HasPrefix(r.BuildRef, "sha256:") && digestValue(r.BuildRef) && r.SizeBytes > 0 && r.SizeBytes >= v.Minimum && r.SizeBytes <= vmImageLimit && r.SizeBytes <= v.reservation-v.KernelSize && (v.Source == nil || v.Source.Size == r.SizeBytes) && r.ColdBoots >= 2 && r.GuestKernel != "" &&
		r.VerifiedAt.After(time.Now().Add(-environmentProbeTTL)) && !r.VerifiedAt.After(time.Now().Add(time.Minute)) && v.matchesKernel(cfg, r) && cfg.trustedImageAgent(r.GuestAgentSHA256) && (v.receipt != nil || cfg.OutputAgentSHA256 == "" || cfg.trustedOutputAgent(r.GuestAgentSHA256))
}

func (c RuntimeBinding) trustedImageAgent(agent string) bool {
	if !digestPattern.MatchString(agent) {
		return false
	}
	return c.CatalogArtifact.GuestAgentDigest == "sha256:"+agent || c.OutputAgentSHA256 == agent ||
		slices.Contains(c.LegacyGuestAgentSHA256, agent) || slices.Contains(c.LegacyOutputAgentSHA256, agent)
}

func (c RuntimeBinding) trustedOutputAgent(agent string) bool {
	if !digestPattern.MatchString(agent) {
		return false
	}
	return c.OutputAgentSHA256 != "" && c.OutputAgentSHA256 == agent || slices.Contains(c.LegacyOutputAgentSHA256, agent)
}

func (c RuntimeBinding) executionOutputEnabled() bool {
	if c.OutputAgentSHA256 == "" || !digestValue(c.CatalogArtifact.GuestAgentDigest) {
		return false
	}
	return c.trustedOutputAgent(strings.TrimPrefix(c.CatalogArtifact.GuestAgentDigest, "sha256:"))
}
