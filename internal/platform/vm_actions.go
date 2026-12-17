package platform

import (
	"context"
	"github.com/jackc/pgx/v5"
	"slices"
	"time"
)

// All parameters are internal SQL placeholders. Legacy catalog reads must not
// reveal another member's private revisions or expose unpublished artifacts.
func vmCatalogAccess(user, role string) string {
	return `(left(i.template_revision_id,6)<>'vmimg_' OR EXISTS (SELECT 1 FROM vm_image_revisions v WHERE
 v.tenant_id=i.tenant_id AND v.id=i.template_revision_id AND v.state='published'
 AND (v.kind='base' OR v.owner_id=` + user + ` OR ` + role + `='admin')
 AND (v.parent_id IS NULL OR EXISTS(SELECT 1 FROM vm_image_revisions b WHERE b.tenant_id=v.tenant_id AND b.id=v.parent_id AND b.state='published' AND (b.document->>'verification_expires_at')::timestamptz>now()))))`
}

func checkVMAutoCleanup(v vmRow, action string, autoCleanup bool) error {
	if !autoCleanup {
		return nil
	}
	if action != "retry" || v.Kind != "base" || v.State != "failed" || v.receipt != nil {
		return Invalid("Automatic cleanup is only available when retrying a failed base image import.")
	}
	return nil
}

func (s *Service) ChangeVMImage(ctx context.Context, cmd Command, id, action string, version int, metadata VMAttributes, autoCleanup bool) (VMImage, error) {
	if action == "edit" {
		if err := metadata.validate(); err != nil {
			return VMImage{}, err
		}
	}
	auth := func(tx pgx.Tx, a Actor) error {
		if err := vmLock(ctx, tx, a.TenantID); err != nil {
			return err
		}
		v, err := readVM(ctx, tx, a.TenantID, id, " FOR UPDATE")
		if err != nil {
			return err
		}
		if !v.visible(a) {
			return NotFound()
		}
		if !v.canManage(a) || cmd.Console && v.Kind == "custom" && (action == "retry" || action == "complete") {
			return Forbidden()
		}
		return nil
	}
	input := []any{id, version, metadata}
	if autoCleanup {
		input = append(input, true)
	}
	return mutate(ctx, s, cmd, "vm.image."+action, input, auth, func(tx pgx.Tx, a Actor) (VMImage, error) {
		v, err := readVM(ctx, tx, a.TenantID, id, "")
		if err != nil {
			return VMImage{}, err
		}
		if version != v.Version {
			return VMImage{}, StaleVersion()
		}
		if !slices.Contains(v.actions(a), action) || action == "build" {
			return VMImage{}, conflicts("INVALID_STATE", "The requested transition is unavailable.")
		}
		if err := checkVMAutoCleanup(v, action, autoCleanup); err != nil {
			return VMImage{}, err
		}
		if v.Parent != "" && slices.Contains([]string{"publish", "rollback", "complete", "retry", "revalidate"}, action) {
			if _, err = baseVM(ctx, tx, v.tenant, v.Parent); err != nil {
				return VMImage{}, err
			}
		}
		switch action {
		case "edit":
			if err := metadata.VMDeclarations.merge(v.VMDeclarations); err != nil {
				return VMImage{}, err
			}
			v.VMAttributes = metadata
		case "cancel":
			v.Current = false
			if v.receipt == nil {
				v.State = "cancelled"
				v.cleanup = true
			} else {
				v.State = "disabled"
			}
		case "complete", "retry", "revalidate":
			if err := v.checkKernelSource(ctx, tx, false); err != nil {
				return VMImage{}, err
			}
			if _, err = s.vmRuntime(v.tenant, v.Instance); err != nil {
				return VMImage{}, err
			}
			if v.ExpiresAt != nil && !v.ExpiresAt.After(time.Now()) {
				return VMImage{}, conflicts("UPLOAD_EXPIRED", "Upload expired.")
			}
			v.actor = a
			v.Current = false
			v.ErrorCode = ""
			v.State = "queued"
			v.inputsChecked = false
			if autoCleanup {
				v.AutoCleanup = true
			}
		case "disable":
			v.State = "disabled"
			v.Current = false
		case "revoke":
			v.State = "revoked"
			v.Current = false
		case "publish", "rollback":
			cfg, err := s.vmRuntime(v.tenant, v.Instance)
			if err != nil {
				return VMImage{}, err
			}
			factory, _ := vmFactory(cfg)
			receipt, err := factory.LookupImage(ctx, v.tenant, id)
			if err != nil || !v.sameImage(receipt) || !v.verified() {
				return VMImage{}, conflicts("IMAGE_UNVERIFIED", "The immutable build is not available.")
			}
			if _, err = tx.Exec(ctx, `UPDATE vm_image_revisions SET current_release=false,version=version+1,updated_at=clock_timestamp() WHERE tenant_id=$1 AND image_id=$2 AND current_release AND id<>$3`, v.tenant, v.ImageID, v.ID); err != nil {
				return VMImage{}, err
			}
			v.Current = true
			v.State = "published"
		default:
			return VMImage{}, Invalid("Unknown image action.")
		}
		if v.receipt != nil {
			if err = v.catalog(ctx, tx); err != nil {
				return VMImage{}, err
			}
		}
		if err = v.save(ctx, tx); err != nil {
			return VMImage{}, err
		}
		return v.view(a), audit(ctx, tx, cmd, "vm.image."+action, id, v.State)
	})
}

func (v vmRow) catalog(ctx context.Context, tx pgx.Tx) error {
	status := "disabled"
	if v.State == "published" {
		status = "enabled"
	}
	_, err := tx.Exec(ctx, `UPDATE environment_images SET status=$3,name=$4,tags=$5,version=version+1 WHERE tenant_id=$1 AND template_revision_id=$2`, v.tenant, v.ID, status, v.Name, v.Tags)
	return err
}

func vmPlanAccess(user, role string) string {
	return `(left(e.template_revision_id,6)<>'vmimg_' OR EXISTS (SELECT 1 FROM vm_image_revisions v WHERE v.tenant_id=e.tenant_id AND v.id=e.template_revision_id AND (v.kind='base' OR v.owner_id=` + user + ` OR ` + role + `='admin')))`
}
