package mcpapi

import (
	"context"
	"encoding/json"

	"runisle/internal/platform"
)

func (s *toolsServer) workspaceData(ctx context.Context, actor platform.Actor, w platform.Workspace) (map[string]any, error) {
	revision, err := s.service.GetRevision(ctx, actor, w.ProjectID, w.BaseRevisionID)
	if err != nil {
		return nil, err
	}
	if len(revision.Items) > platform.MaxProjectSources {
		return nil, platform.Unsupported("This revision exceeds the source count supported by the MCP workspace contract.")
	}
	sources := make([]map[string]string, 0, len(revision.Items))
	for _, item := range revision.Items {
		source := map[string]string{"source_id": item.InputID(), "source_type": item.SourceType,
			"revision_id": item.RevisionID, "mount_path": item.MountPath}
		if item.SourceType == "git" {
			source["repository_id"] = item.RepositoryID
			for _, head := range w.GitHeads {
				if head.RepositoryID == item.RepositoryID && head.Head != "" {
					source["revision_id"] = head.Head
					break
				}
			}
		}
		sources = append(sources, source)
	}
	scope := "host_local"
	if w.DurabilityScope != nil {
		scope = *w.DurabilityScope
	}
	result := map[string]any{
		"workspace_id": w.ID, "project_id": w.ProjectID, "base_revision": w.BaseRevisionID,
		"project_revision_manifest_id": w.BaseRevisionID, "per_source_revisions": sources,
		"state": "prepared", "save_state": w.SaveState, "dirty_state": w.DirtyState,
		"durability": w.Durability, "durability_scope": scope, "writer_lease_owner": w.WriterID,
		"current_generation": w.CurrentGeneration, "checkpoint_generation": w.CheckpointGeneration,
		"last_checkpoint_id": w.LastCheckpointID, "last_durable_checkpoint_id": nil, "last_durable_checkpoint_at": nil,
		"plan_id": w.PreparedPlanID,
	}
	if len(w.GitHeads) == 1 && w.GitHeads[0].Branch != "" {
		result["branch"] = w.GitHeads[0].Branch
	}
	return result, nil
}

func (s *toolsServer) getWorkspace(ctx context.Context, call caller, a arguments) (string, any, error) {
	return s.readWorkspaceStatus(ctx, call, a, false)
}

func (s *toolsServer) workspaceStatus(ctx context.Context, call caller, a arguments) (string, any, error) {
	return s.readWorkspaceStatus(ctx, call, a, true)
}

type workspaceNotice struct {
	data    map[string]any
	warning string
}

func (s *toolsServer) readWorkspaceStatus(ctx context.Context, call caller, a arguments, verify bool) (string, any, error) {
	w, info, err := s.service.WorkspaceStorageStatus(ctx, call.Actor, a.text("workspace_id"), "", verify)
	if err != nil {
		return "", nil, err
	}
	out, err := s.workspaceData(ctx, call.Actor, w)
	if err != nil {
		return "", nil, err
	}
	out["attached_sandbox_id"], out["runtime_instance_id"] = info.SandboxID, info.RuntimeID
	if info.Attachment != "detached" {
		out["state"] = info.Attachment
	}
	if verify && w.LastCheckpointID != nil && info.Recovery != "verified" {
		out["durability"], out["state"] = "none", "recovery_"+info.Recovery
	}
	if w.SaveState == "failed" {
		message := "CHECKPOINT_NOT_CONFIRMED"
		if w.RecoveryReason != nil {
			message = *w.RecoveryReason
		}
		if w.CheckpointFailedAt != nil {
			message += " at " + w.CheckpointFailedAt.UTC().Format("2006-01-02T15:04:05Z")
		}
		if w.UnconfirmedSince != nil {
			message += ". Unconfirmed since " + w.UnconfirmedSince.UTC().Format("2006-01-02T15:04:05Z")
		}
		if w.UnconfirmedUntil != nil {
			message += ". Stop confirmed at " + w.UnconfirmedUntil.UTC().Format("2006-01-02T15:04:05Z")
		}
		return success(workspaceNotice{out, message + ". Check the last confirmed checkpoint. Later Guest changes are unverified."}, nil)
	}
	return success(out, nil)
}

func (s *toolsServer) listWorkspaces(ctx context.Context, call caller, a arguments) (string, any, error) {
	var page platform.WorkspacePage
	var err error
	if session := a.text("session_id"); session != "" {
		page, err = s.service.ListSessionWorkspaces(ctx, call.Actor, a.text("project_id"), session, a.text("cursor"), a.integer("limit", 50))
	} else {
		page, err = s.service.ListWorkspaces(ctx, call.Actor, a.text("project_id"), a.text("cursor"), a.integer("limit", 50))
	}
	if err != nil {
		return "", nil, err
	}
	items := make([]map[string]any, 0, len(page.Items))
	for _, item := range page.Items {
		wire, err := s.workspaceData(ctx, call.Actor, item)
		if err != nil {
			return "", nil, err
		}
		items = append(items, wire)
	}
	return success(map[string]any{"items": items, "next_cursor": page.NextCursor}, nil)
}

func (s *toolsServer) diffWorkspace(ctx context.Context, call caller, a arguments) (string, any, error) {
	maxBytes := a.integer("max_bytes", 1<<20)
	// Platform returns manifest entries. The tool contract exposes only their paths.
	diff, err := s.service.DiffWorkspace(ctx, call.Actor, a.text("workspace_id"), a.text("base_revision"), max(maxBytes, 1024))
	if err != nil {
		return "", nil, err
	}
	changed := make([]string, 0, len(diff.Changed))
	for _, file := range diff.Changed {
		changed = append(changed, file.Path)
	}
	nonfit := false
	limit := func(paths []string) []string {
		for i, path := range paths {
			encoded, _ := json.Marshal(path)
			maxBytes -= len(encoded) + 1
			if maxBytes < 0 {
				nonfit = true
				return paths[:i]
			}
		}
		return paths
	}
	changed, deleted := limit(changed), limit(diff.Deleted)
	return success(map[string]any{"workspace_id": diff.WorkspaceID, "base_revision": diff.BaseRevision, "generation": diff.Generation,
		"changed_files": changed, "deleted_files": deleted, "truncated": diff.Truncated || nonfit}, nil)
}

func (s *toolsServer) prepareWorkspace(ctx context.Context, call caller, a arguments) (string, any, error) {
	fields := make(arguments, len(a))
	for key, value := range a {
		if key != "expected_version" {
			fields[key] = value
		}
	}
	input, err := decode[platform.WorkspacePrepareInput](fields)
	input.Version = a.optionalInt("expected_version")
	if err != nil {
		return "", nil, platform.Invalid("Invalid workspace preparation fields.")
	}
	return operationResult(s.service.PrepareWorkspace(ctx, a.command(call), input))
}

func (s *toolsServer) exportWorkspace(ctx context.Context, call caller, a arguments) (string, any, error) {
	revision := a.text("project_revision_manifest_id")
	if legacy := a.text("revision"); legacy != "" {
		if revision != "" && revision != legacy {
			return "", nil, platform.Invalid("Both revision fields must select the same project manifest.")
		}
		revision = legacy
	}
	input := platform.WorkspaceExportRequest{Format: a.text("format"), Revision: revision, Repository: a.text("repository_id")}
	return success(s.service.CreateWorkspaceExport(ctx, a.command(call), a.text("workspace_id"), input))
}
