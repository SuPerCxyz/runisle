package platform

import (
	"context"
	"errors"
	"time"
)

// StorageRef 是租户内逻辑引用。持久对象由项目清单和摘要定位，无需暴露路径。
type WorkspaceStorage struct {
	WorkspaceID    string     `json:"workspace_id"`
	Version        int        `json:"workspace_version"`
	StorageRef     string     `json:"storage_ref"`
	Backend        string     `json:"backend"`
	Scope          string     `json:"durability_scope"`
	Available      bool       `json:"available"`
	Capabilities   []string   `json:"capabilities"`
	Attachment     string     `json:"attachment_state"`
	SandboxID      *string    `json:"attached_sandbox_id"`
	RuntimeID      *string    `json:"runtime_instance_id"`
	Recovery       string     `json:"recovery_state"`
	CheckpointID   *string    `json:"checkpoint_id"`
	Generation     *int       `json:"checkpoint_generation"`
	CheckedAt      *time.Time `json:"checked_at"`
	VerifiedBytes  *int64     `json:"verified_bytes"`
	VerifiedDigest *string    `json:"verified_manifest_digest"`
}

func (s *Service) workspaceAttachment(ctx context.Context, actor Actor, w workspaceRecord, status *WorkspaceStorage) error {
	status.Attachment = "detached"
	if w.WriterLease == nil {
		return nil
	}
	status.Attachment = "writer_lease"
	b, err := scanSandbox(s.pool.QueryRow(ctx, `SELECT `+sandboxFields+sandboxJoin+`
		AND b.workspace_id=$4 AND b.workspace_lease_id=$5 AND b.workspace_lease_epoch=$6
		AND w.writer_lease_id=b.workspace_lease_id AND w.writer_epoch=b.workspace_lease_epoch
		AND `+unresolvedWorkspaceGuest, actor.TenantID, actor.UserID, actor.Role, w.ID, *w.WriterLease, w.WriterEpoch))
	if sessionNotFound(err) {
		if w.WriterID == nil {
			status.Attachment = "detached"
		}
		return nil
	}
	if err != nil {
		return err
	}
	status.SandboxID, status.RuntimeID = &b.ID, &b.RuntimeInstanceID
	status.Attachment = "reserved"
	switch {
	case w.WriterID == nil || b.HostUnverified || b.State == "UNKNOWN" || b.State == "FAILED":
		status.Attachment = "unverified"
	case b.State == "RUNNING" && b.Readiness.WorkspaceReady && b.Readiness.GuestAgentReady && b.Readiness.BuildVerified:
		status.Attachment = "materialized"
	}
	return nil
}

const maxRecoveryCheckBytes = 256 << 20

var errCheckLimit = errors.New("workspace verification budget exceeded")

type inventorySource interface {
	queryRow
	queryRows
}

func (s *Service) verifyRecovery(ctx context.Context, actor Actor, c Checkpoint) (int64, error) {
	return s.verifyCheckpointBytes(ctx, s.pool, actor, c)
}

func (s *Service) verifyCheckpointBytes(ctx context.Context, source inventorySource, actor Actor, c Checkpoint) (int64, error) {
	digest, err := contentDigest(c.Files)
	if err != nil || digest != c.ManifestDigest {
		return 0, errSnapshotDigest
	}
	var bytes int64
	var objects int
	account := func(file File) error {
		if !file.valid() {
			return errSnapshotDigest
		}
		objects += len(file.objects())
		if file.Size > maxRecoveryCheckBytes-bytes || objects > maxManifestFiles+maxUploadChunks {
			return errCheckLimit
		}
		bytes += file.Size
		return nil
	}
	if len(c.Files) > maxManifestFiles {
		return 0, errCheckLimit
	}
	for _, file := range c.Files {
		if err := account(file); err != nil {
			return 0, err
		}
	}
	if err := s.verifyManifest(ctx, source, actor.TenantID, c.ProjectID, c.Files); err != nil {
		return 0, err
	}
	if _, err := inspectWorkspaceGit(ctx, source, actor, c, s.objects, account); err != nil {
		return 0, err
	}
	return bytes, ctx.Err()
}

// Query metadata without reading every object. An explicit checkpoint selection
// or workspace_status request triggers bounded verification of just that point.
func (s *Service) WorkspaceStorageStatus(ctx context.Context, actor Actor, id, selected string, latest bool) (Workspace, WorkspaceStorage, error) {
	var info WorkspaceStorage
	if !ValidID(id) || selected != "" && (!ValidID(selected) || latest) {
		return Workspace{}, info, Invalid("Select a single workspace checkpoint.")
	}
	summary := func(actor Actor) (workspaceRecord, error) {
		return scanWorkspace(s.pool.QueryRow(ctx, `SELECT `+workspaceSummaryFields+`,NULL::jsonb,w.writer_lease_id,w.private_owner_id,NULL::jsonb `+workspaceJoins+
			` WHERE w.tenant_id=$1 AND w.id=$4 AND p.state<>'deleted' AND `+readProjectPermission+` AND `+readPrivateWorkspace, actor.TenantID, actor.UserID, actor.Role, id))
	}
	w, err := summary(actor)
	if err != nil {
		return Workspace{}, info, err
	}
	ref, err := contentDigest([]string{"workspace", actor.TenantID, w.ProjectID, id})
	if err != nil {
		return Workspace{}, info, err
	}
	info = WorkspaceStorage{WorkspaceID: id, Version: w.Version, StorageRef: "local-" + ref, Backend: "local_objects", Scope: "host_local", Capabilities: []string{}, CheckpointID: w.LastCheckpointID, Generation: w.CheckpointGeneration, Recovery: "none"}
	if store := s.objects; store != nil {
		info.Available = store.backend.available(ctx)
		if info.Available {
			info.Capabilities = []string{"checkpoint", "restore_copy", "materialize_copy"}
		}
	}
	if selected != "" {
		info.CheckpointID = &selected
	}
	if info.CheckpointID != nil {
		info.Recovery = "unchecked"
		if selected != "" || latest {
			if selected != "" {
				var generation int
				if err := s.pool.QueryRow(ctx, `SELECT generation FROM workspace_checkpoints WHERE tenant_id=$1 AND project_id=$2 AND workspace_id=$3 AND id=$4`, actor.TenantID, w.ProjectID, w.ID, selected).Scan(&generation); err != nil {
					return Workspace{}, WorkspaceStorage{}, visibleError(err)
				}
				info.Generation = &generation
			}
			info.Recovery = "unavailable"
			if info.Available {
				s.checkRecoveryPoint(ctx, actor, w, &info)
			}
			// 验证可能跨越撤权或新一代写入。禁止给过期主体返回恢复证据。
			actor, err = s.RevalidateActor(ctx, actor)
			if err != nil {
				return Workspace{}, WorkspaceStorage{}, err
			}
			current, err := summary(actor)
			if err != nil {
				return Workspace{}, WorkspaceStorage{}, err
			}
			if current.Version != w.Version {
				return Workspace{}, WorkspaceStorage{}, StaleVersion()
			}
			w = current
		}
	}
	if err := s.workspaceAttachment(ctx, actor, w, &info); err != nil {
		return Workspace{}, WorkspaceStorage{}, err
	}
	return w.Workspace, info, nil
}

func (s *Service) checkRecoveryPoint(ctx context.Context, actor Actor, w workspaceRecord, info *WorkspaceStorage) {
	select {
	case s.objects.checks <- struct{}{}:
		defer func() { <-s.objects.checks }()
	default:
		info.Recovery = "busy"
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	c, err := readCheckpoint(ctx, s.pool, actor, w, *info.CheckpointID)
	var size int64
	if err == nil {
		size, err = s.verifyRecovery(ctx, actor, c)
	}
	now := time.Now().UTC()
	info.CheckedAt = &now
	var problem *Error
	switch {
	case err == nil:
		info.Recovery = "verified"
		info.VerifiedBytes, info.VerifiedDigest = &size, &c.ManifestDigest
	case errors.Is(err, errCheckLimit) || ctx.Err() != nil:
		info.Recovery = "limit"
	case errors.Is(err, errObjectUnavailable) || errors.Is(err, errInvalidGitArchive) || errors.Is(err, errSnapshotDigest) || errors.As(err, &problem) && (problem.Code == "NEEDS_SYNC" || problem.Code == "CONTENT_CONFLICT" || problem.Code == "INVALID_ARGUMENT"):
		info.Recovery = "damaged"
	default:
		info.Recovery = "unavailable"
	}
}
