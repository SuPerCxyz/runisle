package platform

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/runtime"
)

const (
	sandboxVolumeAttach = "sandbox.volume_attach"
	sandboxVolumeDetach = "sandbox.volume_detach"
)

type volumeMount struct {
	VolumeID string `json:"volume_id"`
	Version  int    `json:"version"`
}

func checkVolumeTarget(b sandboxRecord) error {
	if b.WorkspaceID != nil || b.SessionBound || b.PlanID != nil || b.ParentTestOperation != nil || b.NativeSnapshotID != nil || valueOrEmpty(b.Budget.IdleAction) == "hibernate" {
		return conflicts("BINDING_CONFLICT", "Use a stopped standalone sandbox without a workspace, plan, snapshot or automatic hibernation.")
	}
	if b.HostUnverified {
		return volumeUncertain()
	}
	if b.State != "STOPPED" || b.Readiness.DesiredState != "STOPPED" {
		return conflicts("REQUIRES_STOP_RECONFIGURE", "Confirm a controlled stop before changing the volume.")
	}
	return nil
}

func volumeUncertain() *Error {
	return conflicts("ATTACHMENT_UNCERTAIN", "The source Guest, local disk identity or exclusive writer cannot be verified.")
}

func checkVolumeOwner(ctx context.Context, provider runtime.Provider, b sandboxRecord, v volumeRecord, tenant string, initial bool) error {
	if provider.Kind() != runtime.NativeKind || !supportsVolumes(provider) || v.HostID != b.RuntimeInstanceID || v.Identity != b.ProviderIdentity ||
		v.ProjectID != nil && *v.ProjectID != b.ProjectID || v.Backup || v.OperationID != nil {
		return conflicts("BINDING_CONFLICT", "The disk must be writable and local to the same project and Host.")
	}
	probe, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	ref := b.ref()
	// A rejected creation has no Provider ID. A staged but failed creation
	// must still return its matching stopped Host claim before we fence it.
	failed := !initial && b.State == "FAILED"
	if failed && ref.ID == "" {
		ref.ID = ref.CreationKey
	}
	var observed runtime.Instance
	if !failed || b.CreateDispatched {
		var err error
		observed, err = provider.Get(probe, ref)
		if err != nil || observed.ID != ref.ID || observed.State != "stopped" {
			return volumeUncertain()
		}
	}
	if initial {
		if !observed.GracefulShutdown || !observed.ScratchPreserved && observed.Volume == nil {
			return conflicts("NEEDS_SYNC", "The original working disk lacks a confirmed stop and preservation receipt.")
		}
	} else if b.Volume == nil || b.Volume.VolumeID != v.ID || b.Volume.Epoch != v.Epoch ||
		(!failed || b.CreateDispatched) && (observed.Volume == nil || *observed.Volume != *b.Volume) {
		return volumeUncertain()
	}
	action := "observe"
	if failed {
		action = "fence"
	}
	receipt, err := provider.(runtime.VolumeProvider).Volume(probe, runtime.VolumeRequest{Action: action, TenantID: tenant, VolumeID: v.ID, SizeMiB: v.SizeMiB, Epoch: v.Epoch, FilesystemID: v.FilesystemID})
	if err != nil || receipt.OwnerID != "" || receipt.Epoch != v.Epoch || receipt.VolumeID != v.ID || receipt.SizeMiB != v.SizeMiB || receipt.FilesystemID != v.FilesystemID {
		return volumeUncertain()
	}
	return nil
}

func (s *Service) VolumeAttachment(ctx context.Context, cmd Command, id, sandbox, path string, attach bool, version *int) (Operation, error) {
	if path != "" && path != "." {
		return Operation{}, Unsupported("Only the root of the isolated workspace (.) is supported for a local volume.")
	}
	if !ValidID(id) || !ValidID(sandbox) {
		return Operation{}, Invalid("Specify a local volume and a sandbox.")
	}
	kind := sandboxVolumeDetach
	if attach {
		kind = sandboxVolumeAttach
	}
	return mutate(ctx, s, cmd, kind, []any{cmd.Actor.KeyID, id, sandbox, version}, func(tx pgx.Tx, actor Actor) error {
		if err := authorizeSandboxWrite(ctx, tx, actor, sandbox, nil); err != nil {
			return err
		}
		_, err := readVolume(ctx, tx, actor, id, false)
		return err
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		b, err := readOwnSandbox(ctx, tx, actor, sandbox, true)
		if err != nil {
			return Operation{}, err
		}
		if err := rejectConfiguredGuest(ctx, tx, actor.TenantID, sandbox); err != nil {
			return Operation{}, err
		}

		v, err := readVolume(ctx, tx, actor, id, true)
		if err != nil {
			return Operation{}, err
		}
		if v.Owner != actor.UserID {
			return Operation{}, Forbidden()
		}
		if version != nil && v.Version != *version {
			return Operation{}, StaleVersion()
		}
		if err := runtimeBusy(ctx, tx, actor, b); err != nil {
			return Operation{}, err
		}
		provider, err := s.providerFor(actor, b)
		if err != nil {
			return Operation{}, err
		}
		if !supportsVolumes(provider) {
			return Operation{}, Unsupported("No verified local volume support on this sandbox.")
		}
		// A lease timeout never fences the former writer. Keep the original
		// owner and epoch until an authenticated stop and disk receipt agree.
		if attach && (v.SandboxID != nil || v.State == "uncertain") {
			volumeState(ctx, tx, actor, &v)
			if v.State == "uncertain" {
				return Operation{}, volumeUncertain()
			}
		}
		if attach {
			if err := checkVolumeTarget(b); err != nil {
				return Operation{}, err
			}
			if b.Volume != nil {
				return Operation{}, conflicts("VOLUME_BUSY", "Detach the current volume first.")
			}
			if err := requireOffline(v, version); err != nil {
				return Operation{}, err
			}
			if err := checkVolumeOwner(ctx, provider, b, v, actor.TenantID, true); err != nil {
				return Operation{}, err
			}
			if _, _, err = s.checkPowerStart(ctx, tx, actor, b); err != nil {
				return Operation{}, err
			}
			return enqueuePower(ctx, tx, actor, cmd, b, kind, runtimeOperation{SandboxID: b.ID, Volume: &volumeMount{VolumeID: v.ID, Version: v.Version}})
		}
		if valueOrEmpty(v.SandboxID) != b.ID || b.Volume == nil || b.Volume.VolumeID != id {
			return Operation{}, NotFound()
		}
		if b.HostUnverified || b.State == "UNKNOWN" || b.State == "CLEANUP_FAILED" || valueOrEmpty(v.Observed) == "uncertain" && b.State == "RUNNING" {
			return Operation{}, volumeUncertain()
		}
		if b.State != "STOPPED" && b.State != "KILLED" && b.State != "DELETED" && b.State != "FAILED" {
			return Operation{}, conflicts("REQUIRES_STOP_RECONFIGURE", "Stop the sandbox before detaching.")
		}
		if err := checkVolumeOwner(ctx, provider, b, v, actor.TenantID, false); err != nil {
			return Operation{}, err
		}
		if _, err = currentActor(ctx, tx, actor); err != nil {
			return Operation{}, err
		}
		if _, err = tx.Exec(ctx, `DELETE FROM volume_attachments WHERE tenant_id=$1 AND volume_id=$2 AND sandbox_id=$3`, actor.TenantID, id, sandbox); err != nil {
			return Operation{}, err
		}
		if _, err = tx.Exec(ctx, `UPDATE volumes SET state='available',version=version+1,generation=generation+1,digest=NULL WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id); err != nil {
			return Operation{}, err
		}
		if _, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET version=version+1 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, sandbox); err != nil {
			return Operation{}, err
		}
		op, err := completedSandboxOperation(ctx, tx, cmd, b, kind)
		if err != nil {
			return Operation{}, err
		}
		op.ObservedMountState = "detached"
		return op, publishMountObservation(ctx, tx, actor.TenantID, op.ID, "detached")
	})
}

func reserveLocalVolume(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord, provider runtime.Provider, job *claim, key string, request *volumeMount) error {
	if err := checkVolumeTarget(b); err != nil {
		return err
	}
	initial := request != nil
	if !initial && b.Volume == nil || initial && b.Volume != nil {
		return volumeUncertain()
	}
	if request == nil {
		request = &volumeMount{VolumeID: b.Volume.VolumeID}
	}
	v, err := readVolume(ctx, tx, actor, request.VolumeID, true)
	if err != nil {
		return err
	}
	if initial {
		if err := requireOffline(v, &request.Version); err != nil {
			return err
		}
	} else if valueOrEmpty(v.SandboxID) != b.ID {
		return volumeUncertain()
	}
	if err := checkVolumeOwner(ctx, provider, b, v, actor.TenantID, initial); err != nil {
		return err
	}
	if _, err = currentActor(ctx, tx, actor); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE volumes SET state='attached',project_id=$3,digest=NULL,epoch=epoch+1,version=version+1
		WHERE tenant_id=$1 AND id=$2 AND clock_timestamp()<$4`, actor.TenantID, v.ID, b.ProjectID, minDeadline(b.absoluteDeadline(), b.resumeDeadline()))
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return conflicts("EXPIRED", "The sandbox expired while checking the local disk.")
	}
	_, err = tx.Exec(ctx, `INSERT INTO volume_attachments(tenant_id,volume_id,sandbox_id,operation_id,holder_host_id,expires_at,writer_epoch,creation_key,state)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8,'reserved') ON CONFLICT(tenant_id,volume_id) DO UPDATE
		SET operation_id=excluded.operation_id,expires_at=excluded.expires_at,writer_epoch=excluded.writer_epoch,creation_key=excluded.creation_key,state='reserved'`,
		actor.TenantID, v.ID, b.ID, job.ID, b.RuntimeInstanceID, b.absoluteDeadline(), v.Epoch+1, key)
	return err
}

func publishVolumeObservation(ctx context.Context, tx pgx.Tx, job *claim, b sandboxRecord, result runtimeResult) error {
	if b.Volume == nil {
		return nil
	}
	a := b.Volume
	state := "uncertain"
	if result.Problem == nil {
		switch result.State {
		case "RUNNING":
			if !powerOperation(job.Kind) && result.Readiness.Volume == nil {
				return nil
			}
			if result.Readiness.Volume != nil && *result.Readiness.Volume == *a {
				state = "mounted"
			}
		case "STOPPED", "KILLED", "DELETED":
			state = "offline"
		case "PAUSED":
			return nil
		default:
			if result.State == "" {
				return nil
			}
		}
	}
	tag, err := tx.Exec(ctx, `UPDATE volume_attachments SET state=$6 WHERE tenant_id=$1 AND volume_id=$2 AND sandbox_id=$3 AND writer_epoch=$4 AND creation_key=$5`, a.TenantID, a.VolumeID, b.ID, a.Epoch, b.CreationKey, state)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errLeaseLost
	}
	if state == "mounted" {
		if _, err := tx.Exec(ctx, `UPDATE volumes SET verified_size_mb=size_mb WHERE tenant_id=$1 AND id=$2 AND epoch=$3`, a.TenantID, a.VolumeID, a.Epoch); err != nil {
			return err
		}
		if job.Kind == sandboxVolumeAttach {
			return publishMountObservation(ctx, tx, a.TenantID, job.ID, state)
		}
	}
	return nil
}
