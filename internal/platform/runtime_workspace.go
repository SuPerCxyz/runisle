package platform

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestarchive"
	"runisle/internal/runtime"
)

type workspaceReservation struct {
	CheckpointID string
	Generation   *int
	LeaseID      string
	Epoch        *int64
}

func (s *Service) reserveSandboxWorkspace(ctx context.Context, tx pgx.Tx, actor Actor, project, workspace string, generation *int, expires time.Time) (workspaceReservation, error) {
	var reservation workspaceReservation
	w, err := readWorkspace(ctx, tx, actor, workspace, true)
	if err != nil {
		return reservation, err
	}
	if w.ProjectID != project {
		return reservation, NotFound()
	}
	if generation != nil && *generation != w.CurrentGeneration {
		return reservation, conflicts("PLAN_STALE", "The workspace generation changed before the sandbox was reserved.")
	}
	if w.WriterID != nil {
		return reservation, conflicts("WORKSPACE_BUSY", "The workspace already has a current writer.")
	}
	if err := checkWorkspaceReleased(ctx, tx, actor.TenantID, workspace); err != nil {
		return reservation, err
	}
	reservation.CheckpointID = valueOrEmpty(w.LastCheckpointID)
	if reservation.CheckpointID == "" || w.CheckpointGeneration == nil || *w.CheckpointGeneration != w.CurrentGeneration {
		if err := s.verifyManifest(ctx, tx, actor.TenantID, w.ProjectID, w.Files); err != nil {
			return reservation, err
		}
		checkpoint, err := saveCheckpoint(ctx, tx, actor, w, nil)
		if err != nil {
			return reservation, err
		}
		reservation.CheckpointID = checkpoint.ID
	}
	reservation.Generation, reservation.LeaseID = &w.CurrentGeneration, NewID("lease")
	var epoch int64
	err = tx.QueryRow(ctx, `UPDATE workspaces SET writer_id=$3,writer_lease_id=$4,writer_epoch=writer_epoch+1,
		writer_expires_at=$5,version=version+1,updated_at=now() WHERE tenant_id=$1 AND id=$2 AND generation=$6 AND writer_epoch=$7
		AND (writer_expires_at IS NULL OR writer_expires_at<=clock_timestamp()) RETURNING writer_epoch`,
		actor.TenantID, workspace, actor.UserID, reservation.LeaseID, expires, w.CurrentGeneration, w.WriterEpoch).Scan(&epoch)
	if errors.Is(err, pgx.ErrNoRows) {
		return reservation, conflicts("WORKSPACE_BUSY", "The workspace writer or generation changed.")
	}
	reservation.Epoch = &epoch
	return reservation, err
}

func (b sandboxRecord) verifyWorkspaceFence(ctx context.Context, query queryRow, actor Actor, lock bool) error {
	if b.WorkspaceID == nil || b.WorkspaceCheckpoint == nil || b.WorkspaceGeneration == nil || b.WorkspaceLeaseID == nil || b.WorkspaceLeaseEpoch == nil {
		return conflicts("WORKSPACE_NOT_READY", "The sandbox does not have a pinned workspace checkpoint and lease.")
	}
	w, err := readWorkspace(ctx, query, actor, *b.WorkspaceID, lock)
	if err != nil {
		return err
	}
	if w.ProjectID != b.ProjectID || w.CurrentGeneration != *b.WorkspaceGeneration {
		return conflicts("WORKSPACE_BUSY", "The workspace no longer matches the sandbox's generation.")
	}
	return w.fence(actor, WriteFence{LeaseID: *b.WorkspaceLeaseID, Epoch: *b.WorkspaceLeaseEpoch})
}

func (s *Service) materializeSandboxWorkspace(ctx context.Context, actor Actor, b sandboxRecord, provider runtime.Provider, result *runtimeResult) {
	if b.WorkspaceID == nil || result.Problem != nil || result.State != "RUNNING" {
		return
	}
	if !result.Readiness.BuildVerified || !result.Readiness.GuestAgentReady {
		result.Problem = conflicts("GUEST_NOT_READY", "The runtime did not verify its Guest before materialization.")
		return
	}
	if err := b.verifyWorkspaceFence(ctx, s.pool, actor, false); err != nil {
		result.Problem = runtimeProblem(err)
		return
	}
	importer, ok := provider.(runtime.WorkspaceImporter)
	if !ok || !runtime.GuestWorkspaceAvailable(provider) {
		result.Problem = Unsupported("The runtime cannot materialize the fixed workspace checkpoint.")
		return
	}
	archive, err := s.prepareWorkspaceArchive(ctx, actor, *b.WorkspaceID, *b.WorkspaceCheckpoint, workspaceArchiveOptions{restoreGit: provider.Kind() == runtime.NativeKind})
	if err != nil {
		result.Problem = runtimeProblem(err)
		return
	}
	defer archive.Close()
	descriptor := guestarchive.Receipt{Binding: guestarchive.Binding{WorkspaceID: *b.WorkspaceID, IncarnationID: b.Readiness.IncarnationID,
		Generation: int64(*b.WorkspaceGeneration), LeaseEpoch: *b.WorkspaceLeaseEpoch}, Size: archive.Size, SHA256: archive.SHA256,
		GitMetadata: archive.containsGit}
	ref := runtime.Ref{ID: result.Observed.ID, CreationKey: b.CreationKey}
	receipt, err := importer.ImportWorkspace(ctx, ref, descriptor, archive)
	if err != nil {
		result.Problem = runtimeProblem(err)
		return
	}
	if receipt != descriptor {
		result.Problem = conflicts("WORKSPACE_RECEIPT_MISMATCH", "The Guest did not confirm the fixed checkpoint and workspace lease.")
		return
	}
	result.WorkspaceArchive = &receipt
}

func publishSandboxWorkspace(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord, receipt guestarchive.Receipt) error {
	actor, err := currentActor(ctx, tx, actor)
	if err != nil {
		return err
	}
	if err := authorizeProjectWrite(ctx, tx, actor, b.ProjectID); err != nil {
		return err
	}
	if err := b.verifyWorkspaceFence(ctx, tx, actor, true); err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `UPDATE runtime_sandboxes b SET workspace_archive_sha256=$3 FROM workspaces w
		WHERE b.tenant_id=$1 AND b.id=$2 AND b.active_operation_id=$4 AND b.incarnation_id=$5 AND b.ownership_generation=$6
		AND w.tenant_id=b.tenant_id AND w.id=b.workspace_id AND w.writer_id=$7 AND w.writer_lease_id=b.workspace_lease_id
		AND w.writer_epoch=$8 AND w.writer_epoch=b.workspace_lease_epoch AND w.generation=$9 AND w.generation=b.workspace_generation
		AND w.writer_expires_at>clock_timestamp()`, actor.TenantID, b.ID, receipt.SHA256, b.ActiveOperation, receipt.IncarnationID,
		b.Ownership, actor.UserID, receipt.LeaseEpoch, receipt.Generation)
	if err == nil && tag.RowsAffected() != 1 {
		return conflicts("WORKSPACE_BUSY", "The lease or sandbox incarnation changed before the checkpoint receipt was published.")
	}
	return err
}

func releaseSandboxWorkspace(ctx context.Context, tx pgx.Tx, tenant string, b sandboxRecord) error {
	if b.WorkspaceLeaseID == nil {
		return nil
	}
	_, err := tx.Exec(ctx, `UPDATE workspaces SET writer_id=NULL,writer_lease_id=NULL,writer_expires_at=NULL,
		version=version+1,updated_at=now() WHERE tenant_id=$1 AND id=$2 AND writer_lease_id=$3 AND writer_epoch=$4`,
		tenant, b.WorkspaceID, b.WorkspaceLeaseID, b.WorkspaceLeaseEpoch)
	return err
}
