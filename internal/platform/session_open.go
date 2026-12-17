package platform

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type SessionOpen struct {
	fetched            *remoteFetchPlan
	privateTarget      bool
	SessionID          string            `json:"session_id,omitempty"`
	Namespace          string            `json:"client_namespace,omitempty"`
	ExternalRef        string            `json:"external_session_ref,omitempty"`
	ExplicitProjectID  string            `json:"explicit_project_id,omitempty"`
	Hints              ResolveHints      `json:"hints,omitempty"`
	Mode               string            `json:"resume_mode"`
	WorkspaceID        string            `json:"workspace_id,omitempty"`
	Baseline           SessionBaseline   `json:"baseline,omitempty"`
	ImageRevision      string            `json:"image_revision_id,omitempty"`
	InjectionProfiles  []json.RawMessage `json:"injection_profile_refs,omitempty"`
	TemplateID         string            `json:"template_id,omitempty"`
	RequestedVCPU      int               `json:"requested_vcpu,omitempty"`
	RequestedMemoryMB  int               `json:"requested_memory_mb,omitempty"`
	LifecyclePolicy    json.RawMessage   `json:"lifecycle_policy,omitempty"`
	ExpectedVersion    *int              `json:"expected_version,omitempty"`
	ProjectKind        string            `json:"project_kind,omitempty"`
	EnvironmentContext json.RawMessage   `json:"environment_context,omitempty"`
	EnvironmentRequest json.RawMessage   `json:"environment_request,omitempty"`
}

type SessionBaseline struct {
	CheckpointID        string          `json:"checkpoint_id,omitempty"`
	RevisionID          string          `json:"revision_id,omitempty"`
	ProjectRevision     string          `json:"project_revision_manifest_id,omitempty"`
	EmptyManifestID     string          `json:"empty_project_manifest_id,omitempty"`
	TestSuiteRevisionID string          `json:"test_suite_revision_id,omitempty"`
	RemoteRef           string          `json:"remote_ref,omitempty"`
	SourceRefs          json.RawMessage `json:"source_refs,omitempty"`
	PerSourceRevisions  json.RawMessage `json:"per_source_revisions,omitempty"`
}

type SessionOpening struct {
	ID                    string                 `json:"session_id"`
	Resolution            *ProjectResolution     `json:"resolution,omitempty"`
	Stage                 string                 `json:"stage"`
	OperationID           *string                `json:"operation_id"`
	WorkspaceIDs          []string               `json:"workspace_ids"`
	SandboxID             *string                `json:"sandbox_id"`
	GuestAgentReady       bool                   `json:"guest_agent_ready"`
	WorkspaceReady        bool                   `json:"workspace_ready"`
	ImageReady            bool                   `json:"image_ready"`
	ToolsReady            bool                   `json:"tools_ready"`
	RequiredAction        string                 `json:"required_action"`
	SyncPlanID            *string                `json:"sync_plan_id"`
	BindingVersion        int                    `json:"binding_version"`
	ProjectKind           string                 `json:"project_kind,omitempty"`
	EnvironmentContext    json.RawMessage        `json:"environment_context,omitempty"`
	EnvironmentResolution *EnvironmentResolution `json:"environment_resolution,omitempty"`
	PlanID                *string                `json:"plan_id,omitempty"`
	TemplateRevisionID    *string                `json:"template_revision_id,omitempty"`
	RuntimeInstanceID     *string                `json:"runtime_instance_id,omitempty"`
	VerificationArtifacts []string               `json:"verification_artifact_ids,omitempty"`
}

func (o SessionOpening) Status() string {
	switch {
	case o.Resolution != nil && o.Resolution.Status == "binding_conflict":
		return "conflict"
	case o.Stage == "needs_sync":
		return "needs_sync"
	case o.Stage == "resolving" || o.Stage == "needs_environment_selection":
		return "needs_selection"
	case o.Stage == "starting_sandbox":
		return "accepted"
	case o.Stage == "ready":
		return "ok"
	default:
		return "unavailable"
	}
}

type SessionSyncPlan struct {
	ID             string          `json:"sync_plan_id"`
	ProjectID      string          `json:"project_id"`
	Mode           string          `json:"resume_mode"`
	RequiredAction string          `json:"required_action"`
	MissingID      *string         `json:"missing_revision_id"`
	Baseline       json.RawMessage `json:"baseline"`
}

func (s *Service) GetSessionSyncPlan(ctx context.Context, actor Actor, session, id string) (SessionSyncPlan, error) {
	if !ValidID(id) {
		return SessionSyncPlan{}, Invalid("Invalid sync plan ID.")
	}
	if _, err := s.GetSession(ctx, actor, session); err != nil {
		return SessionSyncPlan{}, err
	}
	plan := SessionSyncPlan{ID: id}
	err := s.pool.QueryRow(ctx, `SELECT sp.project_id,sp.resume_mode,sp.required_action,sp.missing_revision_id,sp.requested_baseline
		FROM session_sync_plans sp JOIN projects p ON (p.tenant_id,p.id)=(sp.tenant_id,sp.project_id)
		WHERE sp.tenant_id=$1 AND sp.session_id=$4 AND sp.id=$5 AND p.state<>'deleted' AND `+readProjectPermission,
		actor.TenantID, actor.UserID, actor.Role, session, id).Scan(&plan.ProjectID, &plan.Mode, &plan.RequiredAction, &plan.MissingID, &plan.Baseline)
	return plan, visibleError(err)
}

func (s *Service) OpenSession(ctx context.Context, cmd Command, input SessionOpen) (SessionOpening, error) {
	if len(input.InjectionProfiles) > 0 {
		return SessionOpening{}, Unsupported("Required environment injection is not configured. No session was opened.")
	}
	if input.ImageRevision != "" {
		if input.TemplateID != "" || len(input.EnvironmentRequest) > 0 {
			return SessionOpening{}, Invalid("Select one image revision or environment.")
		}
		input.TemplateID, input.ImageRevision = input.ImageRevision, ""
	}
	if err := input.validate(); err != nil {
		return SessionOpening{}, err
	}
	if input.Hints.ExplicitProjectID == "" {
		input.Hints.ExplicitProjectID = input.ExplicitProjectID
	}
	input.ExplicitProjectID = ""
	proof := input.Hints.LocalRepositoryToken
	if proof == "" && input.Hints.LocalConnectorID != "" && input.Hints.ExplicitProjectID == "" && input.Hints.ManifestID == "" && len(input.Hints.IdentityHints) == 0 {
		return SessionOpening{}, LocalSourceUnavailable()
	}
	input.Hints.LocalRepositoryToken = ""
	var receipt any = input
	if proof != "" {
		receipt = []any{"signed_connector", cmd.Actor.KeyID, input}
	}
	var locked EnvironmentRequest
	if len(input.EnvironmentRequest) > 0 {
		if err := json.Unmarshal(input.EnvironmentRequest, &locked); err != nil {
			return SessionOpening{}, Invalid("The environment request is invalid.")
		}
	}
	open := func() (SessionOpening, error) {
		blocked := false
		result, err := mutate(ctx, s, cmd, "session.open", receipt, func(tx pgx.Tx, actor Actor) error {
			if err := sessionWriter(tx, actor); err != nil {
				return err
			}
			if err := checkSessionApplications(ctx, tx, actor, input.Hints.IdentityHints); err != nil {
				return err
			}
			if proof != "" {
				var err error
				input.Hints.verifiedConnectorProject, err = checkedConnector(ctx, tx, actor, input.Hints.LocalConnectorID, proof, ConnectorAction{Purpose: "open", Key: cmd.Key, Opening: &input})
				if err != nil {
					return err
				}
			}
			if input.Mode == "new_from_remote_ref" {
				if err := s.checkFetchReceipt(ctx, tx, actor, cmd, input); err != nil {
					return err
				}
			}
			if locked.Mode == "locked_plan" {
				var err error
				blocked, err = blockedSessionPlan(ctx, tx, actor, input, locked.PlanID)
				if err != nil {
					return err
				}
			}
			if input.Namespace != "" {
				var namespace string
				err := tx.QueryRow(ctx, `SELECT namespace FROM session_clients WHERE tenant_id=$1 AND principal_id=$2 AND namespace=$3`,
					actor.TenantID, actor.UserID, input.Namespace).Scan(&namespace)
				if errors.Is(err, pgx.ErrNoRows) {
					return Forbidden()
				}
				return err
			}
			return nil
		}, func(tx pgx.Tx, actor Actor) (SessionOpening, error) {
			if blocked {
				session, err := findOrCreateSession(ctx, tx, actor, cmd, input)
				if err != nil {
					return SessionOpening{}, err
				}
				return unavailableSessionPlan(session.ID), nil
			}
			return s.openSession(ctx, tx, actor, cmd, input)
		})
		// Original success receipts may contain a project, plan and workspace
		// that the caller can no longer read. Recheck even on key replay.
		if err == nil && blocked {
			return unavailableSessionPlan(result.ID), nil
		}
		return result, err
	}
	out, err := open()
	var plan *remoteFetchPlan
	if errors.As(err, &plan) {
		if err = s.executeFetch(ctx, cmd, plan); err != nil {
			return SessionOpening{}, err
		}
		input.fetched = plan
		out, err = open()
		if err == nil && (out.Resolution == nil || out.Resolution.SelectedProject == nil || *out.Resolution.SelectedProject != plan.Base.ProjectID) {
			return SessionOpening{}, fetchConflict()
		}
	}
	if err != nil {
		return SessionOpening{}, err
	}
	if project := out.Resolution.SelectedProject; project != nil {
		if _, err := s.GetProject(ctx, cmd.Actor, *project); err != nil {
			return SessionOpening{}, err
		}
	}
	for _, candidate := range out.Resolution.Candidates {
		_, err := s.GetProject(ctx, cmd.Actor, candidate.ID)
		if err != nil {
			return SessionOpening{}, err
		}
	}
	if out.OperationID != nil && out.SandboxID != nil {
		return s.readSessionLaunch(ctx, cmd.Actor, out)
	}
	return out, nil
}

func (input SessionOpen) validate() error {
	if input.SessionID != "" && !ValidID(input.SessionID) ||
		input.Namespace != "" && !validName(input.Namespace, 256) ||
		input.ExternalRef != "" && (!validName(input.ExternalRef, 256) || input.Namespace == "") {
		return Invalid("Invalid business session or client reference.")
	}
	if input.ExplicitProjectID != "" && input.Hints.ExplicitProjectID != "" && input.ExplicitProjectID != input.Hints.ExplicitProjectID {
		return Invalid("The two explicit project IDs must match.")
	}
	if input.Mode != "continue_workspace" && input.Mode != "new_from_saved_revision" && input.Mode != "new_from_remote_ref" {
		return Invalid("Invalid Workspace resume mode.")
	}
	if input.Mode == "continue_workspace" && !ValidID(input.WorkspaceID) {
		return Invalid("Continuing a Workspace requires its ID.")
	}
	if input.Mode == "new_from_remote_ref" {
		if input.Baseline.selected() != "" || input.WorkspaceID != "" || len(input.Baseline.PerSourceRevisions) > 0 || len(input.Baseline.SourceRefs) > 0 && input.Baseline.RemoteRef != "" {
			return Invalid("Choose one remote baseline only.")
		}
		if len(input.Baseline.SourceRefs) != 0 {
			var refs []struct {
				Ref string `json:"remote_ref"`
			}
			if json.Unmarshal(input.Baseline.SourceRefs, &refs) != nil || len(refs) == 0 {
				return Invalid("Specify at least one Git source ref.")
			}
			if slices.ContainsFunc(refs, func(ref struct {
				Ref string `json:"remote_ref"`
			}) bool {
				return !validSessionRef(ref.Ref)
			}) {
				return Invalid("A Git ref cannot be a URL or contain control characters.")
			}
		} else if !validSessionRef(input.Baseline.RemoteRef) {
			return Invalid("A Git ref cannot be empty, be a URL or contain control characters.")
		}
	}
	if input.Mode == "new_from_saved_revision" && input.Baseline.selected() == "" {
		return Invalid("Supply one fixed revision or checkpoint.")
	}
	if input.TemplateID != "" && len(input.EnvironmentRequest) != 0 {
		return Invalid("Choose either a legacy template or an environment request.")
	}
	if input.RequestedVCPU < 0 || input.RequestedVCPU > 256 || input.RequestedMemoryMB < 0 ||
		input.RequestedMemoryMB > 0 && input.RequestedMemoryMB < 128 || input.RequestedMemoryMB > 1048576 {
		return Invalid("Requested workspace compute is outside the supported range.")
	}
	return nil
}

func validSessionRef(value string) bool {
	return value != "" && !strings.ContainsAny(value, ":\r\n\x00")
}

func (b SessionBaseline) selected() string {
	for _, id := range []string{b.CheckpointID, b.RevisionID, b.ProjectRevision, b.EmptyManifestID, b.TestSuiteRevisionID} {
		if id != "" {
			return id
		}
	}
	return ""
}

func findOrCreateSession(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, input SessionOpen) (Session, error) {
	var refHash []byte
	if input.ExternalRef != "" {
		sum := sha256.Sum256([]byte(input.ExternalRef))
		refHash = sum[:]
	}
	id := input.SessionID
	created := false
	if id == "" {
		id = NewID("session")
		tag, err := tx.Exec(ctx, `INSERT INTO business_sessions(tenant_id,principal_id,id,client_namespace,external_ref_hash)
			VALUES($1,$2,$3,NULLIF($4,''),$5) ON CONFLICT DO NOTHING`, actor.TenantID, actor.UserID, id, input.Namespace, refHash)
		if err != nil {
			return Session{}, err
		}
		created = tag.RowsAffected() == 1
		if !created {
			err := tx.QueryRow(ctx, `SELECT id FROM business_sessions WHERE tenant_id=$1 AND principal_id=$2
				AND client_namespace=$3 AND external_ref_hash=$4`, actor.TenantID, actor.UserID, input.Namespace, refHash).Scan(&id)
			if err != nil {
				return Session{}, visibleError(err)
			}
		}
	}
	session, err := readSession(ctx, tx, actor, id, true)
	if err != nil {
		return Session{}, err
	}
	if session.State == "closed" {
		return Session{}, conflicts("SESSION_CLOSED", "The business session is closed.")
	}
	if input.ExpectedVersion != nil && ((!created && session.Version != *input.ExpectedVersion) || (created && *input.ExpectedVersion != 0)) {
		return Session{}, StaleVersion()
	}
	if input.SessionID != "" && input.Namespace != "" {
		var captured bool
		err := tx.QueryRow(ctx, `SELECT COALESCE(client_namespace=$3 AND ($4::bytea IS NULL OR external_ref_hash=$4),false)
			FROM business_sessions WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id, input.Namespace, refHash).Scan(&captured)
		if errors.Is(err, pgx.ErrNoRows) || err == nil && !captured {
			return Session{}, NotFound()
		}
		if err != nil {
			return Session{}, err
		}
	}
	if created {
		err = record(ctx, tx, cmd, nil, nil, "session.create", id, "active")
	}
	return session, err
}

func (s *Service) openSession(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, input SessionOpen) (SessionOpening, error) {
	session, err := findOrCreateSession(ctx, tx, actor, cmd, input)
	if err != nil {
		return SessionOpening{}, err
	}
	out := SessionOpening{ID: session.ID, BindingVersion: session.BindingVersion, Stage: "resolving",
		RequiredAction: "select_project", EnvironmentContext: session.EnvironmentContext, WorkspaceIDs: []string{}}
	hints := input.Hints
	baselineProject := ""
	if input.Mode == "continue_workspace" {
		w, err := readWorkspace(ctx, tx, actor, input.WorkspaceID, false)
		if err != nil {
			return SessionOpening{}, err
		}
		baselineProject = w.ProjectID
	} else if input.Mode == "new_from_saved_revision" {
		baselineProject, err = visibleBaselineProject(ctx, tx, actor, input.Baseline)
		if err != nil {
			return SessionOpening{}, err
		}
	}
	if hints.ExplicitProjectID == "" && baselineProject != "" {
		hints.ExplicitProjectID = baselineProject
	}
	resolution, err := s.resolveProject(ctx, tx, actor, session, hints)
	if err != nil {
		return SessionOpening{}, err
	}
	if input.fetched != nil && (resolution.Status != "matched" || resolution.SelectedProject == nil || *resolution.SelectedProject != input.fetched.Base.ProjectID) {
		return SessionOpening{}, fetchConflict()
	}
	out.Resolution = &resolution
	if resolution.Status == "binding_conflict" {
		out.RequiredAction = "confirm_rebind"
		return out, nil
	}
	if resolution.SelectedProject == nil {
		if resolution.Status == "unknown" && input.Hints.RepositoryURL != "" {
			out.Stage, out.RequiredAction = "needs_sync", "connect_local_connector"
		}
		return out, nil
	}
	project := *resolution.SelectedProject
	if baselineProject != "" && baselineProject != project {
		other, err := visibleSessionCandidate(ctx, tx, actor, baselineProject)
		if err != nil {
			return SessionOpening{}, err
		}
		other.Strength, other.Evidence = "strong", []string{"saved_baseline"}
		out.Resolution.conflict(append(slices.Clone(out.Resolution.Candidates), other))
		out.RequiredAction = "confirm_rebind"
		return out, nil
	}
	if err := authorizeProjectWrite(ctx, tx, actor, project); err != nil {
		return SessionOpening{}, err
	}
	var state string
	if err := tx.QueryRow(ctx, `SELECT state,kind FROM projects WHERE tenant_id=$1 AND id=$2`, actor.TenantID, project).Scan(&state, &out.ProjectKind); err != nil {
		return SessionOpening{}, err
	}
	if state != "active" {
		return SessionOpening{}, conflicts("INVALID_STATE", "Only active projects can prepare a workspace.")
	}
	if input.ProjectKind != "" && input.ProjectKind != out.ProjectKind {
		return SessionOpening{}, Invalid("Requested project kind differs from the selected project.")
	}
	if input.Mode == "new_from_remote_ref" {
		var git bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM projects p JOIN project_revision_manifests r
			ON (p.tenant_id,p.id,p.current_revision_id)=(r.tenant_id,r.project_id,r.id)
			WHERE p.tenant_id=$1 AND p.id=$2 AND r.items @> '[{"source_type":"git"}]'::jsonb)`, actor.TenantID, project).Scan(&git); err != nil {
			return SessionOpening{}, err
		}
		if !git {
			return SessionOpening{}, conflicts("SOURCE_REQUIRED", "This project has no registered Git source for a remote ref.")
		}
	}
	if input.Mode == "new_from_saved_revision" {
		raw := input.EnvironmentContext
		if len(raw) == 0 {
			raw = session.EnvironmentContext
		}
		var intent EnvironmentContext
		if len(raw) > 0 && json.Unmarshal(raw, &intent) == nil && intent.TargetID != "" {
			input.privateTarget = true
		}
	}
	prepared, active, err := s.prepareSessionWorkspace(ctx, tx, actor, cmd, project, session.ID, input)
	if err != nil {
		return SessionOpening{}, err
	}
	if len(session.ProjectIDs) == 0 {
		var bound bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM session_project_bindings
			WHERE tenant_id=$1 AND session_id=$2 AND ended_at IS NULL)`, actor.TenantID, session.ID).Scan(&bound); err != nil {
			return SessionOpening{}, err
		}
		if bound {
			return SessionOpening{}, conflicts("BINDING_CONFLICT", "An existing binding must be explicitly switched or removed.")
		}
		if err := insertSessionBinding(ctx, tx, actor, session.ID, project, "primary", session.BindingVersion+1); err != nil {
			return SessionOpening{}, err
		}
		if err := record(ctx, tx, cmd, &project, nil, "session.project.bind", session.ID, "applied"); err != nil {
			return SessionOpening{}, err
		}
		out.BindingVersion++
	}
	if prepared == nil {
		out.Stage, out.RequiredAction = "needs_sync", "upload_delta"
		if input.Mode == "new_from_remote_ref" || input.Baseline.TestSuiteRevisionID != "" {
			out.RequiredAction = "connect_local_connector"
		}
		plan, err := submitSessionSyncPlan(ctx, tx, actor, session.ID, project, out.RequiredAction, input)
		if err != nil {
			return SessionOpening{}, err
		}
		out.SyncPlanID = &plan
	} else {
		out.WorkspaceIDs = []string{prepared.ID}
		if _, err := tx.Exec(ctx, `INSERT INTO session_workspaces(tenant_id,session_id,project_id,workspace_id)
			VALUES($1,$2,$3,$4) ON CONFLICT DO NOTHING`, actor.TenantID, session.ID, project, prepared.ID); err != nil {
			return SessionOpening{}, err
		}
		if err := s.startSessionWorkspace(ctx, tx, actor, cmd, session, *prepared, active, input, &out); err != nil {
			return SessionOpening{}, err
		}
	}
	if len(input.EnvironmentContext) > 0 {
		out.EnvironmentContext = input.EnvironmentContext
	}
	if _, err := tx.Exec(ctx, `UPDATE business_sessions SET stage=$3,binding_version=$4,version=version+1,last_activity_at=now(),
		environment_context=COALESCE($5,environment_context),sandbox_id=COALESCE($7,sandbox_id),
		environment_request=CASE WHEN $8 THEN $6 ELSE COALESCE($6,environment_request) END
		WHERE tenant_id=$1 AND id=$2`, actor.TenantID, session.ID, out.Stage, out.BindingVersion,
		input.EnvironmentContext, input.EnvironmentRequest, out.SandboxID, input.TemplateID != "" || len(input.EnvironmentContext) != 0); err != nil {
		return SessionOpening{}, err
	}
	if err := record(ctx, tx, cmd, &project, out.OperationID, "session.open", session.ID, out.Stage); err != nil {
		return SessionOpening{}, err
	}
	if input.fetched != nil {
		var earliest time.Time
		for _, target := range input.fetched.Targets {
			grant, err := s.fetchGrant(ctx, tx, actor, project, target.Item.RepositoryID, target.Ref)
			if err != nil || grant.Scope != target.Scope {
				return SessionOpening{}, unavailableSecret()
			}
			if earliest.IsZero() || grant.Request.Expires.Before(earliest) {
				earliest = grant.Request.Expires
			}
		}
		return out, checkFetchDeadline(ctx, tx, actor, earliest)
	}
	return out, nil
}

func submitSessionSyncPlan(ctx context.Context, tx pgx.Tx, actor Actor, session, project, action string, input SessionOpen) (string, error) {
	id := NewID("sync")
	_, err := tx.Exec(ctx, `INSERT INTO session_sync_plans(tenant_id,session_id,id,project_id,resume_mode,required_action,missing_revision_id,requested_baseline)
		VALUES($1,$2,$3,$4,$5,$6,NULLIF($7,''),$8)`, actor.TenantID, session, id, project, input.Mode, action, input.Baseline.selected(), input.Baseline)
	return id, err
}

func visibleBaselineProject(ctx context.Context, query queryRow, actor Actor, baseline SessionBaseline) (string, error) {
	table := "project_revision_manifests"
	workspaceJoins := ""
	workspacePermission := ""
	if baseline.CheckpointID != "" {
		table = "workspace_checkpoints"
		workspaceJoins = ` JOIN workspaces w ON (w.tenant_id,w.id)=(r.tenant_id,r.workspace_id)`
		workspacePermission = ` AND ` + readPrivateWorkspace
	} else if baseline.TestSuiteRevisionID != "" {
		table = "test_suite_revisions"
	}
	var project string
	err := query.QueryRow(ctx, `SELECT p.id FROM `+table+` r JOIN projects p ON (r.tenant_id,r.project_id)=(p.tenant_id,p.id)`+workspaceJoins+`
		WHERE p.tenant_id=$1 AND p.state<>'deleted' AND r.id=$4 AND `+readProjectPermission+workspacePermission,
		actor.TenantID, actor.UserID, actor.Role, baseline.selected()).Scan(&project)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	return project, err
}

func (s *Service) prepareSessionWorkspace(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, project, session string, input SessionOpen) (*Workspace, *sessionSandboxStart, error) {
	if input.Mode == "new_from_remote_ref" {
		if s.fetchExchange == nil {
			return nil, nil, nil
		}
		plan, err := s.planSessionFetch(ctx, tx, actor, cmd, project, input)
		if err != nil {
			return nil, nil, err
		}
		if input.fetched == nil {
			return nil, nil, plan
		}
		if plan.Version != input.fetched.Version || plan.Scope != input.fetched.Scope || plan.Base.ID != input.fetched.Base.ID {
			return nil, nil, fetchConflict()
		}
		revision, err := s.publishFetch(ctx, tx, actor, cmd, input.fetched)
		if err != nil {
			return nil, nil, err
		}
		input.Baseline = SessionBaseline{ProjectRevision: revision}
		w, err := s.restoreSessionWorkspace(ctx, tx, actor, cmd, project, input)
		if err != nil {
			return nil, nil, err
		}
		if w == nil {
			return nil, nil, conflicts("NEEDS_SYNC", "Restore missing source content before opening this remote baseline.")
		}
		return w, nil, nil
	}
	if input.Mode == "continue_workspace" {
		w, err := readWorkspace(ctx, tx, actor, input.WorkspaceID, true)
		if err != nil {
			return nil, nil, err
		}
		if w.ProjectID != project {
			return nil, nil, conflicts("BINDING_CONFLICT", "The workspace belongs to another project.")
		}
		if w.WriterID != nil {
			active, err := activeSessionSandbox(ctx, tx, actor, session, w)
			if err != nil {
				return nil, nil, err
			}
			if active == nil {
				return nil, nil, conflicts("WORKSPACE_BUSY", "The workspace has a current writer.")
			}
			return &w.Workspace, active, nil
		}
		if err := s.verifyManifest(ctx, tx, actor.TenantID, project, w.Files); err != nil {
			if errors.Is(err, errObjectUnavailable) {
				return nil, nil, nil
			}
			return nil, nil, err
		}
		return &w.Workspace, nil, nil
	}
	w, err := s.restoreSessionWorkspace(ctx, tx, actor, cmd, project, input)
	return w, nil, err
}

func (s *Service) restoreSessionWorkspace(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, project string, input SessionOpen) (*Workspace, error) {
	revisionID := input.Baseline.selected()
	if input.Baseline.TestSuiteRevisionID != "" {
		err := tx.QueryRow(ctx, `SELECT project_revision_id FROM test_suite_revisions WHERE tenant_id=$1 AND project_id=$2 AND id=$3`,
			actor.TenantID, project, input.Baseline.TestSuiteRevisionID).Scan(&revisionID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
	}
	var checkpoint *Checkpoint
	var owner *string
	if input.Baseline.CheckpointID != "" {
		checkpoint = &Checkpoint{ID: input.Baseline.CheckpointID, ProjectID: project}
		err := tx.QueryRow(ctx, `SELECT c.workspace_id,c.base_revision_id,c.files,c.manifest_digest,w.private_owner_id,c.git_state FROM workspace_checkpoints c
			JOIN workspaces w ON (w.tenant_id,w.id)=(c.tenant_id,c.workspace_id)
			WHERE c.tenant_id=$1 AND `+readPrivateWorkspace+` AND c.project_id=$3 AND c.id=$4`, actor.TenantID, actor.UserID, project, checkpoint.ID).
			Scan(&checkpoint.WorkspaceID, &checkpoint.BaseRevisionID, &checkpoint.Files, &checkpoint.ManifestDigest, &owner, &checkpoint.Git)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		revisionID = checkpoint.BaseRevisionID
	}
	revision, err := readRevision(ctx, tx, actor.TenantID, project, revisionID)
	if sessionNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	base, err := projectFiles(ctx, tx, actor.TenantID, revision)
	if err != nil {
		return nil, err
	}
	if input.Baseline.EmptyManifestID != "" && (len(revision.Items) != 0 || len(base) != 0) {
		return nil, Invalid("The requested empty project manifest contains sources.")
	}
	baseDigest, err := contentDigest(base)
	if err != nil {
		return nil, err
	}
	files, digest := base, baseDigest
	if checkpoint != nil {
		files = checkpoint.Files
		digest, err = contentDigest(files)
		if err != nil {
			return nil, err
		}
		if digest != checkpoint.ManifestDigest {
			return nil, errSnapshotDigest
		}
	}
	if err := s.verifyManifest(ctx, tx, actor.TenantID, project, files); err != nil {
		if errors.Is(err, errObjectUnavailable) {
			return nil, nil
		}
		return nil, err
	}
	if input.privateTarget {
		owner = &actor.UserID
	}
	return s.createSessionWorkspace(ctx, tx, actor, cmd, project, revisionID, files, digest, baseDigest, checkpoint, owner)
}

func (s *Service) createSessionWorkspace(ctx context.Context, tx pgx.Tx, actor Actor, cmd Command, project, revision string,
	files []File, digest, baseDigest string, checkpoint *Checkpoint, owner *string) (*Workspace, error) {
	w, err := insertOwnedWorkspace(ctx, tx, actor, project, revision, "Session workspace", files, digest, baseDigest, owner)
	if err != nil {
		return nil, err
	}
	if checkpoint != nil {
		if err := assignRestoredGit(ctx, tx, actor, &w, checkpoint.Git); err != nil {
			return nil, err
		}
		if _, err := saveCheckpoint(ctx, tx, actor, w, nil); err != nil {
			return nil, err
		}
		w, err = readWorkspace(ctx, tx, actor, w.ID, false)
		if err != nil {
			return nil, err
		}
	}
	return &w.Workspace, record(ctx, tx, cmd, &project, nil, "workspace.create", w.ID, "prepared")
}
