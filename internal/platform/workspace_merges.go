package platform

import (
	"context"
	"maps"
	"path"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
)

type WorkspaceMergePlan struct {
	ID        string    `json:"merge_plan_id"`
	Source    string    `json:"source_workspace_id"`
	Target    string    `json:"target_workspace_id"`
	Gen       int       `json:"target_generation"`
	Conflicts []string  `json:"conflicts"`
	Changed   []string  `json:"changed_files"`
	Expires   time.Time `json:"expires_at"`
}

type workspaceMergeRecord struct {
	WorkspaceMergePlan
	CreatedOperation *string
	Project          string
	TargetDigest     string
	Files            []File
}

func (s *Service) WorkspaceMergeAction(ctx context.Context, cmd Command, name string, fields map[string]any) (any, error) {
	a := environmentArgs(fields)
	switch name {
	case "workspace_merge_plan":
		return s.planWorkspaceMerge(ctx, cmd, a.text("source_workspace_id"), a.text("target_workspace_id"), a.text("base_revision"))
	case "workspace_merge_apply":
		return s.ApplyWorkspaceMergeAtTarget(ctx, cmd, fields, "")
	default:
		return nil, Unsupported("The requested workspace merge action is unavailable.")
	}
}

func (s *Service) planWorkspaceMerge(ctx context.Context, cmd Command, source, target, base string) (WorkspaceMergePlan, error) {
	if !ValidID(source) || !ValidID(target) || !ValidID(base) || source == target {
		return WorkspaceMergePlan{}, Invalid("Two different workspaces and a fixed project baseline are required.")
	}
	var plan WorkspaceMergePlan
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		actor, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		src, err := readWorkspace(ctx, tx, actor, source, false)
		if err != nil {
			return err
		}
		tgt, err := readWorkspace(ctx, tx, actor, target, false)
		if err != nil {
			return err
		}
		if src.ProjectID != tgt.ProjectID || src.BaseRevisionID != base || tgt.BaseRevisionID != base {
			return conflicts("MERGE_CONFLICT", "Both workspaces must have the same fixed project baseline.")
		}
		if src.LastCheckpointID == nil || tgt.LastCheckpointID == nil || src.CheckpointGeneration == nil || tgt.CheckpointGeneration == nil ||
			*src.CheckpointGeneration != src.CurrentGeneration || *tgt.CheckpointGeneration != tgt.CurrentGeneration {
			return conflicts("NEEDS_CHECKPOINT", "Save the current source and target workspace generations before planning a merge.")
		}
		left, err := readCheckpoint(ctx, tx, actor, src, *src.LastCheckpointID)
		if err != nil {
			return err
		}
		right, err := readCheckpoint(ctx, tx, actor, tgt, *tgt.LastCheckpointID)
		if err != nil {
			return err
		}
		if err := verifyMergeCheckpoint(ctx, tx, s, actor, src, left); err != nil {
			return err
		}
		if err := verifyMergeCheckpoint(ctx, tx, s, actor, tgt, right); err != nil {
			return err
		}
		revision, err := readRevision(ctx, tx, actor.TenantID, src.ProjectID, base)
		if err != nil {
			return err
		}
		baseline, err := projectFiles(ctx, tx, actor.TenantID, revision)
		if err != nil {
			return err
		}
		if err := s.verifyManifest(ctx, tx, actor.TenantID, src.ProjectID, baseline); err != nil {
			return err
		}
		merged, changed, conflicting := mergeWorkspaceFiles(baseline, left.Files, right.Files)
		plan = WorkspaceMergePlan{ID: NewID("merge"), Source: source, Target: target, Gen: right.Generation,
			Conflicts: conflicting, Changed: changed}
		return tx.QueryRow(ctx, `INSERT INTO workspace_merge_plans(tenant_id,project_id,id,creator_id,
			base_revision_id,source_workspace_id,source_checkpoint_id,target_workspace_id,target_checkpoint_id,
			target_generation,target_digest,merged_files,conflicts,changes)
			VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13,$14) RETURNING expires_at`, actor.TenantID, src.ProjectID,
			plan.ID, actor.UserID, base, source, left.ID, target, right.ID, right.Generation, right.ManifestDigest, merged, conflicting, changed).Scan(&plan.Expires)
	})
	return plan, err
}

func verifyMergeCheckpoint(ctx context.Context, tx pgx.Tx, s *Service, actor Actor, ws workspaceRecord, cp Checkpoint) error {
	digest, err := contentDigest(cp.Files)
	if err != nil {
		return err
	}
	if cp.BaseRevisionID != ws.BaseRevisionID || cp.Generation != ws.CurrentGeneration || digest != cp.ManifestDigest || digest != ws.FileDigest {
		return errSnapshotDigest
	}
	return s.verifyManifest(ctx, tx, actor.TenantID, ws.ProjectID, cp.Files)
}

func mergeWorkspaceFiles(base, source, target []File) ([]File, []string, []string) {
	ancestor, left, right := fileIndex(base), fileIndex(source), fileIndex(target)
	names := make(map[string]bool, len(ancestor)+len(left)+len(right))
	for _, view := range []map[string]File{ancestor, left, right} {
		for key := range view {
			names[key] = true
		}
	}
	merged := maps.Clone(right)
	changed, conflicting := []string{}, []string{}
	for _, name := range slices.Sorted(maps.Keys(names)) {
		a, l, r := ancestor[name], left[name], right[name]
		switch {
		case reflect.DeepEqual(l, a), reflect.DeepEqual(l, r):
			continue
		case !reflect.DeepEqual(r, a):
			conflicting = append(conflicting, name)
		case l.Path == "":
			delete(merged, name)
			changed = append(changed, name)
		default:
			merged[name] = l
			changed = append(changed, name)
		}
	}
	if len(conflicting) != 0 {
		return []File{}, changed[:min(len(changed), maxManifestFiles)], conflicting[:min(len(conflicting), maxManifestFiles)]
	}
	files, err := sortedManifest(merged)
	if err == nil {
		return files, changed[:min(len(changed), maxManifestFiles)], conflicting
	}
	broken := make(map[string]bool)
	for name, file := range merged {
		for parent := path.Dir(name); parent != "."; parent = path.Dir(parent) {
			if _, exists := merged[parent]; exists {
				broken[name], broken[parent] = true, true
			}
		}
		if file.LinkTarget != "" && !validLinkResolution(merged, file) {
			broken[name] = true
		}
	}
	if len(broken) == 0 {
		for _, name := range changed {
			broken[name] = true
		}
	}
	issues := slices.Sorted(maps.Keys(broken))
	return []File{}, changed[:min(len(changed), maxManifestFiles)], issues[:min(len(issues), maxManifestFiles)]
}

func readWorkspaceMerge(ctx context.Context, query queryRow, actor Actor, id string, lock bool) (workspaceMergeRecord, error) {
	result := workspaceMergeRecord{WorkspaceMergePlan: WorkspaceMergePlan{ID: id}}
	sql := `SELECT m.project_id,m.source_workspace_id,m.target_workspace_id,m.target_generation,m.target_digest,
		m.conflicts,m.changes,m.merged_files,m.expires_at,m.applied_operation_id FROM workspace_merge_plans m
		JOIN projects p ON (m.tenant_id,m.project_id)=(p.tenant_id,p.id)
		JOIN workspaces w ON (m.tenant_id,m.target_workspace_id)=(w.tenant_id,w.id)
		WHERE m.tenant_id=$1 AND m.creator_id=$2 AND m.id=$4 AND ` + readProjectPermission + ` AND ` + readPrivateWorkspace
	if lock {
		sql += ` FOR NO KEY UPDATE OF m`
	}
	err := query.QueryRow(ctx, sql, actor.TenantID, actor.UserID, actor.Role, id).Scan(&result.Project, &result.Source, &result.Target,
		&result.Gen, &result.TargetDigest, &result.Conflicts, &result.Changed, &result.Files, &result.Expires, &result.CreatedOperation)
	return result, visibleError(err)
}

func (s *Service) GetWorkspaceMergePlan(ctx context.Context, actor Actor, target, id string) (WorkspaceMergePlan, error) {
	if !ValidID(target) || !ValidID(id) {
		return WorkspaceMergePlan{}, Invalid("A target workspace and merge plan are required.")
	}
	result, err := readWorkspaceMerge(ctx, s.pool, actor, id, false)
	if err != nil {
		return WorkspaceMergePlan{}, err
	}
	if result.Target != target {
		return WorkspaceMergePlan{}, NotFound()
	}
	return result.WorkspaceMergePlan, nil
}

func (s *Service) ApplyWorkspaceMergeAtTarget(ctx context.Context, cmd Command, fields map[string]any, targetID string) (Operation, error) {
	args := environmentArgs(fields)
	id, gen, version := args.text("merge_plan_id"), args.num("expected_target_generation", -1), args.int("expected_version")
	if !ValidID(id) || gen < 0 || (targetID != "" && !ValidID(targetID)) {
		return Operation{}, Invalid("An authorized merge plan and expected target generation are required.")
	}
	return mutate(ctx, s, cmd, "workspace.merge", []any{id, gen, version}, func(tx pgx.Tx, actor Actor) error {
		plan, err := readWorkspaceMerge(ctx, tx, actor, id, false)
		if err != nil {
			return err
		}
		if targetID != "" && plan.Target != targetID {
			return NotFound()
		}
		if err := authorizeProjectWrite(ctx, tx, actor, plan.Project); err != nil {
			return err
		}
		return requireProjectOwnerGrant(ctx, tx, actor, plan.Project)
	}, func(tx pgx.Tx, actor Actor) (Operation, error) {
		plan, err := readWorkspaceMerge(ctx, tx, actor, id, true)
		if err != nil {
			return Operation{}, err
		}
		if gen != plan.Gen {
			return Operation{}, StaleVersion()
		}
		if plan.CreatedOperation != nil {
			return scanOperation(tx.QueryRow(ctx, `SELECT `+operationFields+` FROM operations o WHERE o.tenant_id=$1 AND o.id=$2`,
				actor.TenantID, *plan.CreatedOperation))
		}
		if time.Now().After(plan.Expires) {
			return Operation{}, conflicts("MERGE_PLAN_EXPIRED", "Generate a current merge plan before applying it.")
		}
		if len(plan.Conflicts) != 0 {
			return Operation{}, conflicts("MERGE_CONFLICT", "Resolve the reported file conflicts and create a new merge plan.")
		}
		target, err := readWorkspace(ctx, tx, actor, plan.Target, true)
		if err != nil {
			return Operation{}, err
		}
		if target.CurrentGeneration != gen || target.FileDigest != plan.TargetDigest || (version != nil && target.Version != *version) {
			return Operation{}, StaleVersion()
		}
		if target.WriterID != nil {
			return Operation{}, conflicts("WORKSPACE_BUSY", "Release the target writer before applying this merge.")
		}
		if err := taskWorkspaceWritable(ctx, tx, actor.TenantID, target.ID); err != nil {
			return Operation{}, err
		}
		if err := s.verifyManifest(ctx, tx, actor.TenantID, plan.Project, plan.Files); err != nil {
			return Operation{}, err
		}
		digest, err := contentDigest(plan.Files)
		if err != nil {
			return Operation{}, err
		}
		if digest != target.FileDigest {
			tag, err := tx.Exec(ctx, `UPDATE workspaces SET files=$5,file_digest=$6,generation=generation+1,version=version+1,updated_at=now()
				WHERE tenant_id=$1 AND id=$2 AND generation=$3 AND file_digest=$4
				AND (writer_expires_at IS NULL OR writer_expires_at<=clock_timestamp())`,
				actor.TenantID, target.ID, gen, target.FileDigest, plan.Files, digest)
			if err != nil {
				return Operation{}, err
			}
			if tag.RowsAffected() != 1 {
				return Operation{}, StaleVersion()
			}
		}
		op, err := completeWorkspaceMerge(ctx, tx, cmd, actor, plan)
		if err != nil {
			return Operation{}, err
		}
		return op, record(ctx, tx, cmd, &plan.Project, &op.ID, "workspace.merge", target.ID, "succeeded")
	})
}

func completeWorkspaceMerge(ctx context.Context, tx pgx.Tx, cmd Command, actor Actor, plan workspaceMergeRecord) (Operation, error) {
	op, err := scanOperation(tx.QueryRow(ctx, `INSERT INTO operations AS o(tenant_id,id,user_id,key_id,project_id,resource_id,kind,request_id,payload,
		status,completed_at) VALUES($1,$2,$3,$4,$5,$6,'workspace.merge',$7,'{}','succeeded',now()) RETURNING `+operationFields,
		actor.TenantID, NewID("op"), actor.UserID, actor.KeyID, plan.Project, plan.Target, cmd.RequestID))
	if err != nil {
		return Operation{}, err
	}
	_, err = tx.Exec(ctx, `UPDATE workspace_merge_plans SET applied_operation_id=$3 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, plan.ID, op.ID)
	return op, err
}

func requireProjectOwnerGrant(ctx context.Context, tx pgx.Tx, actor Actor, project string) error {
	var permitted bool
	err := tx.QueryRow(ctx, `SELECT (owner_id=$3 OR $4='admin') FROM projects WHERE tenant_id=$1 AND id=$2`,
		actor.TenantID, project, actor.UserID, actor.Role).Scan(&permitted)
	if err != nil {
		return visibleError(err)
	}
	if !permitted {
		return Forbidden()
	}
	return nil
}
