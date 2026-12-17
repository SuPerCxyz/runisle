package platform

import (
	"context"
	"github.com/jackc/pgx/v5"
	"slices"
	"strings"
)

// Re-read the published revision for every resume. A hidden private or disabled
// image is not equivalent to a legacy Host without a catalog entry.
func (s *Service) checkVMSandbox(ctx context.Context, tx pgx.Tx, a Actor, b sandboxRecord) (environmentImageRecord, error) {
	if err := s.ensureVMBinding(ctx, tx, a.TenantID, b.TemplateRevisionID); err != nil {
		return environmentImageRecord{}, err
	}
	cfg := s.configuredRuntime(a.TenantID, b.RuntimeInstanceID, b.TemplateRevisionID)
	image, err := readEnvironmentImage(ctx, tx, a, "", b.TemplateRevisionID)
	if err != nil && !sessionNotFound(err) {
		return image, err
	}
	if err != nil || !runtimeImageMatches(cfg, image) || cfg.Provider.Fingerprint() != b.ProviderIdentity ||
		cfg.BuildRef != b.BuildRef || cfg.BuildMarkerSHA256 != b.MarkerSHA256 || image.Status != "enabled" ||
		image.RevisionData.VerificationState != "verified" || image.ProbeID == nil || image.RevisionData.Artifact != cfg.CatalogArtifact {
		return image, conflicts("IMAGE_UNVERIFIED", "The original revision must be authorized, published and verified.")
	}
	return image, nil
}

// A new plan never receives this exception. Only the sandbox already bound to
// the immutable plan can adopt a replacement proof of the exact same build.
// Keep the historical plan and its evidence byte-for-byte unchanged.
func (s *Service) validateSandboxPlan(ctx context.Context, tx pgx.Tx, a Actor, b sandboxRecord, p environmentPlanRecord, creating, rebuild bool) error {
	if !creating && strings.HasPrefix(b.TemplateRevisionID, "vmimg_") && p.Context.TargetID == "" {
		image, err := s.checkVMSandbox(ctx, tx, a, b)
		if err != nil {
			return err
		}
		if valueOrEmpty(b.PlanID) != p.ID || p.ProjectID != b.ProjectID || p.RuntimeInstanceID != b.RuntimeInstanceID || p.RuntimeIdentity != b.ProviderIdentity ||
			p.TemplateRevisionID != b.TemplateRevisionID || p.BuildRef != b.BuildRef || p.Marker != b.MarkerSHA256 || p.Artifact != image.RevisionData.Artifact {
			return conflicts("PLAN_STALE", "The sandbox no longer matches its original plan.")
		}
		if p.ProbeID != *image.ProbeID {
			var original EnvironmentPlatform
			err = tx.QueryRow(ctx, `SELECT platform FROM environment_image_probes WHERE tenant_id=$1 AND id=$2 AND factory_revision_id=$3 AND provider_identity=$4 AND build_ref=$5 AND marker_sha256=$6`, a.TenantID, p.ProbeID, p.TemplateRevisionID, p.RuntimeIdentity, p.BuildRef, p.Marker).Scan(&original)
			if err != nil || original != image.RevisionData.Platform || !sameVMTools(image, p.Tools) {
				return conflicts("PLAN_STALE", "The new proof does not reproduce the original Guest requirements.")
			}
		}
		p.ImageVersion = image.Version
		p.RevalidateAfter = image.ExpiresAt
		p.ProbeID = *image.ProbeID
		p.Constraints.FactoryChoice = false
	}
	_, err := s.validateExecutablePlan(ctx, tx, a, p, rebuild)
	return err
}
func sameVMTools(image environmentImageRecord, tools []selectedEnvironmentTool) bool {
	if image.ProbeID == nil {
		return false
	}
	current := slices.Clone(tools)
	for i := range current {
		current[i].ProbeArtifact = *image.ProbeID
		if !slices.ContainsFunc(image.RevisionData.MeasuredTools, func(measured measuredEnvironmentTool) bool { return measured.selectedEnvironmentTool == current[i] }) {
			return false
		}
	}
	return verifiedToolCombination(image, current)
}
