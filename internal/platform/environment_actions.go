package platform

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

func (s *Service) EnvironmentAction(ctx context.Context, cmd Command, name string, fields map[string]any) (any, error) {
	a := environmentArgs(fields)
	switch name {
	case "image_catalog_register":
		return nil, RetiredImageOperation()
	case "image_build_start", "image_catalog_set_status":
		return nil, Unsupported("This operation requires a user recipe revision or custom image.")
	case "admin_image_build_start":
		return s.startImageBuild(ctx, cmd, a)
	case "image_build_get":
		return s.GetImageBuild(ctx, cmd.Actor, a.text("image_build_id"))
	case "image_catalog_list":
		return listEnvironmentImages(ctx, s.pool, cmd.Actor, a)
	case "image_catalog_get":
		image, err := readImage(ctx, s.pool, cmd.Actor, a.text("image_id"), a.text("template_revision_id"), true)
		return image.environmentImage, err
	case "admin_image_catalog_register":
		return s.registerEnvironmentImage(ctx, cmd, a)
	case "admin_image_catalog_set_status":
		return s.setEnvironmentImageStatus(ctx, cmd, a)
	case "environment_profile_get":
		return readEnvironmentProfile(ctx, s.pool, cmd.Actor, a.text("profile_id"), a.text("profile_revision_id"), "")
	case "environment_profile_list":
		return listEnvironmentProfiles(ctx, s.pool, cmd.Actor, a)
	case "environment_profile_create":
		return s.changeEnvironmentProfile(ctx, cmd, "create", a)
	case "environment_profile_update":
		return s.changeEnvironmentProfile(ctx, cmd, "update", a)
	case "environment_profile_archive":
		return s.changeEnvironmentProfile(ctx, cmd, "archive", a)
	case "project_environment_bind":
		return s.changeEnvironmentBinding(ctx, cmd, a, false)
	case "project_environment_unbind":
		return s.changeEnvironmentBinding(ctx, cmd, a, true)
	case "project_environment_list":
		return listEnvironmentBindings(ctx, s.pool, cmd.Actor, a)
	case "project_environment_history":
		return s.listEnvironmentHistory(ctx, cmd.Actor, a)
	case "environment_analyze":
		return s.analyzeEnvironment(ctx, cmd, a)
	case "vm_image_recommend":
		intent, err := environmentDecode[VMIntent](environmentArgs{"intent": a.businessFields()}, "intent")
		if err != nil {
			return nil, err
		}
		return s.RecommendVMImage(ctx, cmd, intent)
	case "environment_resolve":
		return s.resolveEnvironmentRequest(ctx, cmd, a)
	case "environment_plan_get":
		plan, err := readEnvironmentPlan(ctx, s.pool, cmd.Actor, a.text("plan_id"))
		return plan.ResolvedEnvironmentPlan, err
	case "runtime_provider_get":
		return s.environmentRuntime(ctx, cmd.Actor, a.text("runtime_instance_id"))
	case "runtime_provider_list":
		bindings := s.tenantRuntimes(cmd.Actor.TenantID)
		slices.SortStableFunc(bindings, func(a, b RuntimeBinding) int { return strings.Compare(a.InstanceID, b.InstanceID) })
		limit, after := a.num("limit", 50), a.text("cursor")
		if limit < 1 || limit > 200 || after != "" && !ValidID(after) {
			return nil, Invalid("Invalid runtime provider pagination.")
		}
		page := environmentPage[map[string]any]{Items: make([]map[string]any, 0, min(len(bindings), limit))}
		var last string
		for _, config := range bindings {
			if config.InstanceID <= after || config.InstanceID == last {
				continue
			}
			if len(page.Items) == limit {
				page.Next = &last
				break
			}
			value, err := s.environmentRuntime(ctx, cmd.Actor, config.InstanceID)
			if err != nil {
				return nil, err
			}
			page.Items = append(page.Items, value)
			last = config.InstanceID
		}
		return page, nil
	default:
		return nil, Unsupported("This environment operation is unavailable.")
	}
}

func EnvironmentResultVersion(value any) int {
	switch data := value.(type) {
	case environmentImage:
		return data.Version
	case environmentProfile:
		return data.Version
	case environmentBinding:
		return data.Version
	default:
		return 0
	}
}

func (s *Service) EnvironmentResource(ctx context.Context, actor Actor, kind, id, revision string) (any, error) {
	if !ValidID(id) || (revision != "" && !ValidID(revision)) {
		return nil, NotFound()
	}
	cmd := Command{Actor: actor}
	switch kind {
	case "image":
		image, err := readEnvironmentImage(ctx, s.pool, actor, id, revision)
		return image.environmentImage, err
	case "profile":
		return readEnvironmentProfile(ctx, s.pool, actor, id, revision, "")
	case "plan":
		return s.EnvironmentAction(ctx, cmd, "environment_plan_get", map[string]any{"plan_id": id})
	case "runtime":
		return s.environmentRuntime(ctx, actor, id)
	case "history":
		return s.listEnvironmentHistory(ctx, actor, environmentArgs{"project_id": id})
	default:
		return nil, NotFound()
	}
}

func (s *Service) environmentRuntime(ctx context.Context, actor Actor, id string) (map[string]any, error) {
	config := s.configuredRuntime(actor.TenantID, id, "")
	if config == nil || id == "" {
		return nil, NotFound()
	}
	configured := runtimeInfo(*config)
	caps := make([]environmentObservation, 0)
	image, err := readEnvironmentImage(ctx, s.pool, actor, "", config.TemplateRevisionID)
	if err != nil && !sessionNotFound(err) {
		return nil, err
	}
	observed := make(map[string]bool)
	if image.RevisionData.VerificationState == "verified" && runtimeImageMatches(config, image) {
		caps = environmentProbeObservations(image)
		for _, cap := range caps {
			observed[cap.Name] = true
		}
	}
	known := configured["capabilities"].(map[string]string)
	names := make([]string, 0, len(known))
	for name := range known {
		names = append(names, name)
	}
	for _, name := range sortedEnvironmentValues(names) {
		if !observed[name] {
			caps = append(caps, environmentObservation{Name: name, Status: known[name], Reason: "No matching runtime probe is available.", Evidence: []string{}})
		}
	}
	health := "unknown"
	if len(observed) > 0 {
		health = "healthy"
	}
	return map[string]any{"runtime_instance_id": id, "provider_kind": config.Provider.Kind(), "display_name": id,
		"state": "enabled", "api_version": configured["configured_runtime_version"], "adapter_version": "runisle/1", "capabilities": caps,
		"health": health, "last_checked_at": image.ObservedAt, "version": 1}, nil
}

type environmentHistory struct {
	ID                    string                     `json:"history_id"`
	ProjectID             string                     `json:"project_id"`
	SessionID             *string                    `json:"session_id"`
	BindingID             *string                    `json:"binding_id"`
	Context               EnvironmentContext         `json:"environment_context"`
	PlanID                string                     `json:"desired_plan_id"`
	ObservedTemplate      *string                    `json:"observed_template_revision_id"`
	ObservedRuntime       *string                    `json:"observed_runtime_instance_id"`
	ObservedTools         []measuredEnvironmentTool  `json:"observed_tools"`
	ObservedArtifact      *PinnedEnvironmentArtifact `json:"observed_artifact"`
	RevisionID            string                     `json:"project_revision_manifest_id"`
	CheckpointID          *string                    `json:"checkpoint_id"`
	DependencyFingerprint string                     `json:"dependency_fingerprint"`
	Outcome               string                     `json:"outcome"`
	Evidence              []string                   `json:"evidence_artifact_ids"`
	RecordedAt            time.Time                  `json:"recorded_at"`
}

type environmentHistorySelection struct {
	Origin      string
	Fingerprint string
	Profile     *environmentProfile
	Binding     *environmentBinding
	Workspace   *workspaceRecord
}

func preferredHistoryImage(ctx context.Context, query sessionQuery, actor Actor, input environmentResolveInput,
	history environmentHistorySelection, images []selectedRuntimeImage) (int, error) {
	type build struct {
		Position int                       `json:"position"`
		Revision string                    `json:"revision"`
		Version  int                       `json:"version"`
		Probe    string                    `json:"probe"`
		Tools    []selectedEnvironmentTool `json:"tools"`
	}
	candidates := make([]build, 0, len(images))
	for i, item := range images {
		candidates = append(candidates, build{Position: i, Revision: item.Image.Revision, Version: item.Image.Version,
			Probe: valueOrEmpty(item.Image.ProbeID), Tools: item.Tools})
	}
	var profile, binding, privateOwner *string
	var bindingVersion *int
	if history.Profile != nil {
		profile = &history.Profile.RevisionID
	}
	if history.Binding != nil {
		binding, bindingVersion = &history.Binding.ID, &history.Binding.Version
	}
	// 私有历史只能延续到同一用户的私有工作区，避免将选择痕迹写入共享计划。
	if history.Workspace != nil && valueOrEmpty(history.Workspace.PrivateOwner) == actor.UserID {
		privateOwner = history.Workspace.PrivateOwner
	}
	var targetVersion int
	var targetDigest string
	if input.Target != nil {
		targetVersion, targetDigest = input.Target.Version, input.Target.Digest
	}
	rows, err := query.Query(ctx, `SELECT c.position, max((h.result->>'recorded_at')::timestamptz) AS ready_at
		FROM environment_history h
		JOIN projects p ON (p.tenant_id,p.id)=(h.tenant_id,h.project_id)
		JOIN resolved_environment_plans e ON (e.tenant_id,e.project_id,e.id)=(h.tenant_id,h.project_id,h.plan_id)
		LEFT JOIN workspaces w ON (w.tenant_id,w.project_id,w.id)=(e.tenant_id,e.project_id,e.workspace_id)
		JOIN jsonb_to_recordset($14::jsonb) AS c(position integer, revision text, version integer, probe text, tools jsonb)
			ON (e.template_revision_id,e.image_version,e.probe_id)=(c.revision,c.version,c.probe)
		WHERE h.tenant_id=$1 AND h.project_id=$4 AND p.state='active' AND `+readProjectPermission+`
		AND (w.private_owner_id IS NULL OR w.private_owner_id=$11) AND h.outcome='ready'
		AND e.result->'environment_context'=$5::jsonb AND e.result->>'dependency_fingerprint'=$6
		AND e.result->>'selection_origin'=$7 AND e.profile_revision_id IS NOT DISTINCT FROM $8
		AND e.binding_id IS NOT DISTINCT FROM $9 AND e.binding_version IS NOT DISTINCT FROM $10
		AND (e.constraints->>'TargetVersion')::integer=$12 AND e.constraints->>'TargetDigest'=$13
		AND e.result->'selected_tools'=c.tools
		AND h.result->>'observed_template_revision_id'=c.revision AND h.result->>'observed_runtime_instance_id'=e.result->>'runtime_instance_id'
		AND h.result->'observed_artifact'=e.result->'artifact' AND h.result->>'recorded_at' IS NOT NULL
		GROUP BY c.position ORDER BY ready_at DESC LIMIT 2`, actor.TenantID, actor.UserID, actor.Role, input.Project,
		input.Context, history.Fingerprint, history.Origin, profile, binding, bindingVersion, privateOwner,
		targetVersion, targetDigest, candidates)
	if err != nil {
		return -1, err
	}
	type historicalImage struct {
		position int
		readyAt  time.Time
	}
	latest, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (historicalImage, error) {
		var item historicalImage
		err := row.Scan(&item.position, &item.readyAt)
		return item, err
	})
	if err != nil || len(latest) == 0 || len(latest) == 2 && latest[0].readyAt.Equal(latest[1].readyAt) {
		return -1, err
	}
	return latest[0].position, nil
}

func writeEnvironmentHistory(ctx context.Context, tx pgx.Tx, cmd Command, operation string, plan environmentPlanRecord,
	outcome string, sandbox *sandboxRecord, tools []measuredEnvironmentTool) error {
	row := environmentHistory{ID: NewID("env-history"), ProjectID: plan.ProjectID, BindingID: plan.BindingID,
		Context: plan.Context, PlanID: plan.ID, RevisionID: plan.RevisionID, DependencyFingerprint: plan.DependencyFingerprint,
		Outcome: outcome, RecordedAt: time.Now().UTC(), ObservedTools: []measuredEnvironmentTool{}, Evidence: []string{}}
	if err := tx.QueryRow(ctx, `SELECT b.session_id,b.workspace_checkpoint_id FROM operations o
		LEFT JOIN runtime_sandboxes b ON (b.tenant_id,b.id)=(o.tenant_id,o.resource_id)
		WHERE o.tenant_id=$1 AND o.id=$2`, cmd.Actor.TenantID, operation).Scan(&row.SessionID, &row.CheckpointID); err != nil {
		return err
	}
	row.ObservedTools = append(row.ObservedTools, tools...)
	if sandbox != nil {
		row.ObservedTemplate, row.ObservedRuntime, row.ObservedArtifact = &sandbox.TemplateRevisionID, &sandbox.RuntimeInstanceID, &plan.Artifact
		row.Evidence = []string{plan.ProbeID}
	}
	_, err := tx.Exec(ctx, `INSERT INTO environment_history(tenant_id,project_id,id,plan_id,operation_id,outcome,result,session_id)
		VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT DO NOTHING`, cmd.Actor.TenantID, row.ProjectID, row.ID, plan.ID, operation, row.Outcome, row, row.SessionID)
	return err
}

func (s *Service) listEnvironmentHistory(ctx context.Context, actor Actor, a environmentArgs) (environmentPage[environmentHistory], error) {
	project, limit := a.text("project_id"), a.num("limit", 50)
	if err := readEnvironmentProject(ctx, s.pool, actor, project); err != nil {
		return environmentPage[environmentHistory]{}, err
	}
	rows, err := s.pool.Query(ctx, `SELECT h.result FROM environment_history h
		JOIN resolved_environment_plans e ON (h.tenant_id,h.plan_id)=(e.tenant_id,e.id)
		LEFT JOIN workspaces w ON (w.tenant_id,w.id)=(e.tenant_id,e.workspace_id)
		WHERE h.tenant_id=$1 AND h.project_id=$2 AND h.id>$3 AND ($4='' OR h.session_id=$4)
		AND ($5::jsonb IS NULL OR h.result#>'{environment_context,scope}'=$5)
		AND ($6='' OR h.result#>>'{environment_context,task_kind}'=$6)
		AND ($7='' OR h.result#>>'{environment_context,role}'=$7)
		AND ($8='' OR h.result#>>'{environment_context,target_id}'=$8)
		AND ($9='' OR h.result->>'task_id'=$9) AND ($10='' OR h.result->>'test_run_id'=$10)
		AND (w.private_owner_id IS NULL OR w.private_owner_id=$12) AND `+vmPlanAccess("$12", "$13")+`
		ORDER BY h.id LIMIT $11`, actor.TenantID, project, a.text("cursor"), a.text("session_id"), a.raw("scope"),
		a.text("task_kind"), a.text("role"), a.text("target_id"), a.text("task_id"), a.text("test_run_id"), limit+1, actor.UserID, actor.Role)
	if err != nil {
		return environmentPage[environmentHistory]{}, err
	}
	defer rows.Close()
	items := make([]environmentHistory, 0, limit)
	for rows.Next() {
		var item environmentHistory
		if err := rows.Scan(&item); err != nil {
			return environmentPage[environmentHistory]{}, err
		}
		items = append(items, item)
	}
	return environmentPageOf(items, limit, func(h environmentHistory) string { return h.ID }), rows.Err()
}

func (s *Service) GetEnvironmentEvidence(ctx context.Context, actor Actor, id string) (map[string]any, error) {
	var raw json.RawMessage
	err := s.pool.QueryRow(ctx, `SELECT jsonb_build_object('evidence_id',o.id,'template_revision_id',o.template_revision_id,
		'runtime_instance_id',o.runtime_instance_id,'sandbox_id',o.sandbox_id,'operation_id',o.operation_id,
		'observed_at',o.observed_at,'expires_at',o.expires_at,'outcome',o.outcome,'platform',o.platform,'tools',o.tools,'facts',o.details)
		FROM environment_image_probes o JOIN runtime_sandboxes b ON (b.tenant_id,b.id)=(o.tenant_id,o.sandbox_id)
		JOIN projects p ON (p.tenant_id,p.id)=(b.tenant_id,b.project_id)
		LEFT JOIN workspaces w ON (w.tenant_id,w.id)=(b.tenant_id,b.workspace_id)
		WHERE o.tenant_id=$1 AND o.id=$4 AND ($3='admin' OR sandbox_principal(b)=$2) AND p.state<>'deleted' AND `+readProjectPermission+` AND `+readPrivateWorkspace,
		actor.TenantID, actor.UserID, actor.Role, id).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) && actor.Role == "admin" {
		return readAccessDirectory(ctx, s, actor, func(tx pgx.Tx) (map[string]any, error) {
			var evidence map[string]any
			err := tx.QueryRow(ctx, `SELECT jsonb_build_object('evidence_id',id,'template_revision_id',template_revision_id,
				'runtime_instance_id',runtime_instance_id,'image_build_id',image_build_id,'operation_id',operation_id,
				'observed_at',observed_at,'expires_at',expires_at,'outcome',outcome,'platform',platform,'tools',tools,'facts',details)
				FROM environment_image_probes WHERE tenant_id=$1 AND id=$2 AND image_build_id IS NOT NULL`, actor.TenantID, id).Scan(&evidence)
			return evidence, visibleError(err)
		})
	}
	if err != nil {
		return nil, visibleError(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("decode environment evidence: %w", err)
	}
	return out, nil
}
