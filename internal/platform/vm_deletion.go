package platform

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
)

// Only opaque blocker categories are exposed, never another owner's resources.
type VMDeletion struct {
	ID       string   `json:"template_revision_id"`
	Name     string   `json:"name"`
	Revision int      `json:"revision_number"`
	Version  int      `json:"version"`
	State    string   `json:"state"`
	Reserved int64    `json:"reserved_bytes"`
	Artifact bool     `json:"has_artifact"`
	Allowed  bool     `json:"allowed"`
	Blockers []string `json:"blockers"`
}

func (v vmRow) canDelete() bool {
	if v.cleanup || v.Current {
		return false
	}
	switch v.State {
	case "verified", "disabled", "revoked", "failed", "cancelled", "delete_failed":
		return true
	}
	return false
}

// A plan is immutable history, not a running resource. New consumers take a
// share lock on the revision until their own dependency has been committed.
func lockNewVMReference(ctx context.Context, tx pgx.Tx, tenant, id string) error {
	if !strings.HasPrefix(id, "vmimg_") {
		return nil
	}
	var state string
	if err := tx.QueryRow(ctx, "SELECT state FROM vm_image_revisions WHERE tenant_id=$1 AND id=$2 FOR SHARE", tenant, id).Scan(&state); err != nil {
		return visibleError(err)
	}
	if state != "published" {
		return conflicts("IMAGE_UNVERIFIED", "This revision is not published.")
	}
	return nil
}

func lockProfileVM(ctx context.Context, tx pgx.Tx, a Actor, profile environmentProfile) error {
	var spec environmentProfileSpec
	if err := json.Unmarshal(profile.Spec, &spec); err != nil {
		return err
	}
	return lockNewVMReference(ctx, tx, a.TenantID, spec.Selection.Template)
}

func (s *Service) VMDeletionPreview(ctx context.Context, actor Actor, id string) (VMDeletion, error) {
	var result VMDeletion
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		a, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if err = requireAdmin(tx, a); err != nil {
			return err
		}
		v, err := readVM(ctx, tx, a.TenantID, id, " FOR SHARE")
		if err != nil {
			return visibleError(err)
		}
		if v.State == "deleted" {
			return NotFound()
		}
		result, err = s.vmDeletion(ctx, tx, v)
		return err
	})
	return result, err
}

func (s *Service) vmDeletion(ctx context.Context, tx pgx.Tx, v vmRow) (VMDeletion, error) {
	d := VMDeletion{ID: v.ID, Name: v.Name, Revision: v.Revision, Version: v.Version, State: v.State, Reserved: v.reservation, Artifact: v.receipt != nil, Blockers: []string{}}
	if v.State == "published" || v.Current {
		d.Blockers = append(d.Blockers, "published")
	} else if !v.canDelete() {
		d.Blockers = append(d.Blockers, "processing")
	}
	// A copied kernel no longer needs its source after sealing. A derived
	// revision still requires its parent for eligibility and recovery.
	var sandbox, snapshot, dependent, profile bool
	err := tx.QueryRow(ctx, `
 SELECT EXISTS (SELECT 1 FROM runtime_sandboxes b WHERE b.tenant_id=$1 AND b.template_revision_id=$2
   AND b.state<>'DELETED'),
 EXISTS (SELECT 1 FROM runtime_sandboxes b WHERE b.tenant_id=$1 AND b.template_revision_id=$2
   AND b.state<>'DELETED' AND (b.native_snapshot_id IS NOT NULL OR b.hard_expiry_evidence->'native_recovery' IS NOT NULL OR
   EXISTS (SELECT 1 FROM runtime_native_snapshots n WHERE n.tenant_id=b.tenant_id AND n.sandbox_id=b.id AND n.restored_incarnation_id IS NULL AND NOT n.resumed_in_source))),
 EXISTS (SELECT 1 FROM vm_image_revisions c WHERE c.tenant_id=$1 AND c.state NOT IN ('deleted','cancelled')
   AND (c.parent_id=$2 OR (c.receipt IS NULL AND c.document->>'kernel_revision_id'=$2))),
 EXISTS (SELECT 1 FROM environment_profile_revisions r JOIN environment_profiles p ON (p.tenant_id,p.id)=(r.tenant_id,r.profile_id)
   WHERE r.tenant_id=$1 AND r.spec#>>'{selection,template_revision_id}'=$2 AND
    ((p.state='active' AND p.current_revision_id=r.id) OR EXISTS(SELECT 1 FROM project_environment_bindings b
     WHERE (b.tenant_id,b.profile_id,b.profile_revision_id)=(r.tenant_id,r.profile_id,r.id) AND b.state='active')))
 `, v.tenant, v.ID).Scan(&sandbox, &snapshot, &dependent, &profile)
	if err != nil {
		return d, err
	}
	if sandbox {
		d.Blockers = append(d.Blockers, "sandbox")
	}
	if snapshot {
		d.Blockers = append(d.Blockers, "snapshot")
	}
	if dependent {
		d.Blockers = append(d.Blockers, "dependent")
	}
	if profile {
		d.Blockers = append(d.Blockers, "profile")
	}
	if _, err := s.deletionFactory(ctx, tx, v); err != nil {
		var problem *Error
		if !errors.As(err, &problem) {
			return d, err
		}
		d.Blockers = append(d.Blockers, "runtime_unavailable")
	}
	d.Allowed = len(d.Blockers) == 0
	return d, nil
}

// A different Host must never acknowledge an absent job on behalf of the
// original owner. Even a retry after a lost acknowledgement checks identity.
func (s *Service) deletionFactory(ctx context.Context, tx pgx.Tx, v vmRow) (runtime.ImageFactory, error) {
	cfg, err := s.vmRuntime(v.tenant, v.Instance)
	if err != nil {
		return nil, err
	}
	if v.receipt != nil {
		var owned bool
		if err = tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM environment_images WHERE tenant_id=$1 AND template_revision_id=$2 AND runtime_instance_id=$3 AND provider_identity=$4 AND build_ref=$5 AND marker_sha256=$6)`, v.tenant, v.ID, v.Instance, cfg.Provider.Fingerprint(), v.receipt.BuildRef, v.receipt.MarkerSHA256).Scan(&owned); err != nil {
			return nil, err
		}
		if !owned || !runtime.ValidNativeBuildRef(v.receipt.BuildRef) {
			return nil, Unsupported("Image ownership could not be confirmed.")
		}
	}
	return vmFactory(cfg)
}

func (s *Service) DeleteVMImage(ctx context.Context, cmd Command, id string, version int) (VMImage, error) {
	return mutate(ctx, s, cmd, "vm.image.delete", []any{id, version}, requireAdmin, func(tx pgx.Tx, a Actor) (VMImage, error) {
		if err := vmLock(ctx, tx, a.TenantID); err != nil {
			return VMImage{}, err
		}
		v, err := readVM(ctx, tx, a.TenantID, id, " FOR UPDATE")
		if err != nil {
			return VMImage{}, visibleError(err)
		}
		if v.State == "deleted" {
			return VMImage{}, NotFound()
		}
		if v.Version != version {
			return VMImage{}, StaleVersion()
		}
		preview, err := s.vmDeletion(ctx, tx, v)
		if err != nil {
			return VMImage{}, err
		}
		if !preview.Allowed {
			return VMImage{}, conflicts("IMAGE_IN_USE", "Check the image deletion preview before deleting this revision.")
		}
		v.actor = a
		v.State = "deleting"
		v.ErrorCode = ""
		v.ExpiresAt = nil
		if err = v.save(ctx, tx); err != nil {
			return VMImage{}, err
		}
		return v.view(a), audit(ctx, tx, cmd, "vm.image.delete", id, v.State)
	})
}

// Run under the factory's cross-worker lock. Keep the full reservation until
// both the Host and staging path are clear. Restarting repeats the same job.
func (s *Service) finishVMDeletion(ctx context.Context, v vmRow) error {
	var factory runtime.ImageFactory
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		var err error
		factory, err = s.deletionFactory(ctx, tx, v)
		return err
	})
	if err == nil && v.receipt != nil {
		run, cancel := context.WithTimeout(ctx, 30*time.Second)
		err = factory.ReleaseImage(run, v.tenant, v.ID, v.receipt.BuildRef)
		cancel()
	}
	if err == nil {
		err = os.RemoveAll(s.staging(v.tenant, v.ID))
	}
	failure := err
	return s.transaction(ctx, func(tx pgx.Tx) error {
		cur, err := readVM(ctx, tx, v.tenant, v.ID, " FOR UPDATE")
		if err != nil {
			return err
		}
		if cur.State != "deleting" || cur.Version != v.Version {
			return StaleVersion()
		}
		if failure != nil {
			cur.State = "delete_failed"
			cur.ErrorCode = "IMAGE_DELETE_FAILED"
			var host *runtime.Error
			if errors.As(failure, &host) && host.Code == "IMAGE_BUSY" {
				cur.ErrorCode = "IMAGE_IN_USE"
			}
		} else {
			cur.State = "deleted"
			cur.reservation = 0
		}
		if err = cur.save(ctx, tx); err != nil {
			return err
		}
		return audit(ctx, tx, Command{Actor: v.actor, RequestID: NewID("req")}, "vm.image.delete.finish", v.ID, cur.State)
	})
}
