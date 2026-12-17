package platform

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"
)

type IdentityHint struct {
	Kind        string `json:"kind"`
	Issuer      string `json:"issuer"`
	Fingerprint string `json:"credential_free_fingerprint"`
	ProofRef    string `json:"proof_ref,omitempty"`
}

type ResolveHints struct {
	verifiedConnectorProject string
	ExplicitProjectID        string          `json:"explicit_project_id,omitempty"`
	RepositoryID             string          `json:"repository_id,omitempty"`
	RepositoryURL            string          `json:"repository_url,omitempty"`
	ProviderRepositoryID     string          `json:"provider_repository_id,omitempty"`
	ProjectName              string          `json:"project_name,omitempty"`
	LocalConnectorID         string          `json:"local_connector_id,omitempty"`
	LocalRepositoryToken     string          `json:"local_repository_token,omitempty"`
	HeadRevision             string          `json:"head_revision,omitempty"`
	Branch                   string          `json:"branch,omitempty"`
	Remotes                  []ResolveRemote `json:"remotes,omitempty"`
	ManifestID               string          `json:"manifest_id,omitempty"`
	ProjectKind              string          `json:"project_kind,omitempty"`
	IdentityHints            []IdentityHint  `json:"identity_hints,omitempty"`
	TestSuiteRevisionID      string          `json:"test_suite_revision_id,omitempty"`
	EmptyProjectManifestID   string          `json:"empty_project_manifest_id,omitempty"`
}

type ResolveRemote struct {
	Name      string   `json:"name"`
	FetchURLs []string `json:"fetch_urls"`
	PushURLs  []string `json:"push_urls,omitempty"`
}

type ProjectCandidate struct {
	ID       string   `json:"project_id"`
	Name     string   `json:"display_name"`
	Evidence []string `json:"evidence"`
	Strength string   `json:"strength"`
}

type WorkspaceCandidate struct {
	ID                   string `json:"workspace_id"`
	ProjectID            string `json:"project_id"`
	RevisionID           string `json:"project_revision_manifest_id"`
	Available            bool   `json:"available_for_resume"`
	Suggested            bool   `json:"suggested"`
	Reason               string `json:"unavailability_reason,omitempty"`
	Generation           int    `json:"current_generation"`
	CheckpointGeneration *int   `json:"checkpoint_generation"`
	DirtyState           string `json:"dirty_state"`
	SaveState            string `json:"save_state"`
	Durability           string `json:"durability"`
	DurabilityScope      string `json:"durability_scope"`
}

type ProjectResolution struct {
	ID                 string               `json:"resolution_id"`
	Status             string               `json:"status"`
	SelectedProject    *string              `json:"selected_project_id"`
	Candidates         []ProjectCandidate   `json:"candidates"`
	RequiredAction     string               `json:"required_action"`
	Reason             string               `json:"reason,omitempty"`
	Workspaces         []WorkspaceCandidate `json:"workspace_candidates,omitempty"`
	SuggestedWorkspace *string              `json:"suggested_workspace_id"`
}

type sessionQuery interface {
	queryRow
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

func activeSessionProject(ctx context.Context, query queryRow, actor Actor, id string) (ProjectCandidate, error) {
	var candidate ProjectCandidate
	statement := `SELECT p.id,p.name FROM projects p WHERE p.tenant_id=$1 AND p.state='active' AND p.id=$4 AND ` + readProjectPermission
	err := query.QueryRow(ctx, statement, actor.TenantID, actor.UserID, actor.Role, id).Scan(&candidate.ID, &candidate.Name)
	return candidate, visibleError(err)
}

func visibleSessionCandidate(ctx context.Context, query queryRow, actor Actor, id string) (ProjectCandidate, error) {
	var candidate ProjectCandidate
	err := query.QueryRow(ctx, `SELECT p.id,p.name FROM projects p WHERE p.tenant_id=$1 AND p.state<>'deleted'
		AND p.id=$4 AND `+readProjectPermission, actor.TenantID, actor.UserID, actor.Role, id).Scan(&candidate.ID, &candidate.Name)
	return candidate, visibleError(err)
}

func (s *Service) ResolveProject(ctx context.Context, actor Actor, sessionID string, hints ResolveHints) (ProjectResolution, error) {
	var session Session
	var result ProjectResolution
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		live, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		if sessionID != "" {
			session, err = readSession(ctx, tx, live, sessionID, false)
			if err != nil {
				return err
			}
		}
		if hints.LocalRepositoryToken != "" {
			proof := hints.LocalRepositoryToken
			hints.LocalRepositoryToken = ""
			hints.verifiedConnectorProject, err = checkedConnector(ctx, tx, live, hints.LocalConnectorID, proof, ConnectorAction{Purpose: "resolve", Session: sessionID, Hints: &hints})
			if err != nil {
				return err
			}
		}
		result, err = s.resolveProject(ctx, tx, live, session, hints)
		return err
	})
	if err != nil {
		return ProjectResolution{}, err
	}
	return result, nil
}

func (s *Service) resolveProject(ctx context.Context, query sessionQuery, actor Actor, session Session, hints ResolveHints) (ProjectResolution, error) {
	result := ProjectResolution{ID: NewID("resolve"), Status: "not_found", RequiredAction: "import_project", Candidates: []ProjectCandidate{}}
	if isLocalSource(hints.RepositoryURL) {
		return ProjectResolution{}, LocalSourceUnavailable()
	}
	exact, err := s.exactProjectCandidates(ctx, query, actor, hints)
	if err != nil {
		return result, err
	}
	selected := hints.ExplicitProjectID
	if selected == "" && len(session.ProjectIDs) == 1 {
		selected = session.ProjectIDs[0]
	}
	for _, hint := range hints.IdentityHints {
		var applications []ProjectCandidate
		switch {
		case signedManifest(hint):
			m, verified := verifyManifestBinding(ctx, query, actor, hint)
			if problem, ok := verified.(*Error); ok && problem.Code == "IDENTITY_UNVERIFIED" {
				continue
			}
			if verified != nil {
				return result, verified
			}
			applications, err = queryProjectCandidates(ctx, query, actor, `p.id=$4 AND EXISTS(SELECT 1 FROM project_identities i WHERE
			(i.tenant_id,i.project_id)=(p.tenant_id,p.id) AND i.id=$5 AND i.revoked_at IS NULL AND i.expires_at>clock_timestamp())`, "strong", "registered_manifest", m.Project, m.Identity)
		case issuedReference(hint):
			applications, err = findApplicationProjects(ctx, query, actor, hint, selected)
		default:
			continue
		}
		if err != nil {
			return result, err
		}
		for _, app := range applications {
			if len(exact) < 100 && !slices.ContainsFunc(exact, func(p ProjectCandidate) bool { return p.ID == app.ID }) {
				exact = append(exact, app)
			}
		}
	}
	remote, multiple := hints.fetchRemote()
	if multiple && hints.ExplicitProjectID == "" && hints.RepositoryID == "" && len(exact) == 0 {
		result.Status, result.RequiredAction, result.Reason = "ambiguous", "provide_more_context", "Choose one fetch address or select an authorized project."
		return result, nil
	}
	byRemote, err := s.findAliasCandidates(ctx, query, actor, remote)
	if err != nil {
		return result, err
	}
	// An explicitly chosen project may disambiguate a shared repository.
	// A different proven remote still conflicts with an existing binding.
	chosen := hints.ExplicitProjectID
	if chosen == "" && len(session.ProjectIDs) == 1 {
		chosen = session.ProjectIDs[0]
	}
	if chosen == "" && len(exact) == 1 {
		chosen = exact[0].ID
	}
	if chosen != "" && slices.ContainsFunc(byRemote, func(item ProjectCandidate) bool { return item.ID == chosen }) {
		byRemote = slices.DeleteFunc(byRemote, func(item ProjectCandidate) bool { return item.ID != chosen })
	}
	for _, candidate := range byRemote {
		if !slices.ContainsFunc(exact, func(item ProjectCandidate) bool { return item.ID == candidate.ID }) && len(exact) < 100 {
			exact = append(exact, candidate)
		}
	}
	bound := make([]ProjectCandidate, 0, len(session.ProjectIDs))
	visibleBound := make([]ProjectCandidate, 0, len(session.ProjectIDs))
	for _, id := range session.ProjectIDs {
		visible, err := visibleSessionCandidate(ctx, query, actor, id)
		if err != nil && !sessionNotFound(err) {
			return result, err
		}
		if err == nil {
			visible.Strength, visible.Evidence = "strong", []string{"session_binding"}
			visibleBound = append(visibleBound, visible)
		}
		p, err := activeSessionProject(ctx, query, actor, id)
		if sessionNotFound(err) {
			continue
		}
		if err != nil {
			return result, err
		}
		p.Strength, p.Evidence = "strong", []string{"session_binding"}
		bound = append(bound, p)
	}
	if hints.ExplicitProjectID != "" {
		p, err := activeSessionProject(ctx, query, actor, hints.ExplicitProjectID)
		if sessionNotFound(err) {
			return result, nil
		}
		if err != nil {
			return result, err
		}
		p.Strength, p.Evidence = "explicit", []string{"explicit_project_id"}
		if (len(session.ProjectIDs) > 0 && !slices.Contains(session.ProjectIDs, p.ID)) || conflictingCandidate(exact, p.ID) {
			result.conflict(append([]ProjectCandidate{p}, visibleBound...), exact)
			return result, nil
		}
		if hints.verifiedConnectorProject == p.ID {
			p.Strength = "strong"
			p.Evidence = append(p.Evidence, "local_connector")
		}
		result.Candidates = []ProjectCandidate{p}
	} else if len(bound) > 0 {
		if len(bound) == 1 && conflictingCandidate(exact, bound[0].ID) {
			result.conflict(visibleBound, exact)
			return result, nil
		}
		result.Candidates = bound
	} else if len(session.ProjectIDs) > 0 {
		result.conflict(visibleBound, exact)
		return result, nil
	} else if len(exact) > 0 {
		result.Candidates = exact
	} else {
		result.Candidates, err = weakProjectCandidates(ctx, query, actor, hints.ProjectName, hints.ProjectKind)
		if err != nil {
			return result, err
		}
		if len(result.Candidates) == 0 {
			if hints.needsRemoteChoice() {
				result.Status, result.RequiredAction = "ambiguous", "provide_more_context"
				result.Reason = "Choose a fetch remote from the repository descriptor or select an authorized project."
				return result, nil
			}
			if hints.RepositoryID != "" || hints.RepositoryURL != "" || hints.ProviderRepositoryID != "" || len(hints.Remotes) > 0 ||
				hints.LocalConnectorID != "" || hints.LocalRepositoryToken != "" || len(hints.IdentityHints) > 0 || hints.TestSuiteRevisionID != "" {
				result.Status, result.RequiredAction = "unknown", "provide_more_context"
				result.Reason = "The supplied identity evidence could not be verified."
				if aliasSSHAddress(remote) {
					result.Reason = "Request an administrator mapping for this exact SSH address."
				}
				if _, ok := githubRepositoryPath(remote); ok {
					result.Reason = "Probe this GitHub repository and check the registered project identity."
				}
			}
			return result, nil
		}
	}
	if len(result.Candidates) != 1 || result.Candidates[0].Strength == "weak" {
		result.Status, result.RequiredAction = "ambiguous", "select_project"
		return result, nil
	}
	result.SelectedProject = &result.Candidates[0].ID
	result.Status, result.RequiredAction = "matched", "none"
	result.Workspaces, result.SuggestedWorkspace, err = s.workspaceCandidates(ctx, query, actor, *result.SelectedProject)
	return result, err
}

func (h ResolveHints) needsRemoteChoice() bool {
	if remote, _ := h.fetchRemote(); remote != "" || h.RepositoryID != "" || h.ProviderRepositoryID != "" {
		return false
	}
	var first string
	for _, remote := range h.Remotes {
		if remote.Name == "" {
			continue
		}
		if first == "" {
			first = remote.Name
		} else if remote.Name != first {
			return true
		}
	}
	return false
}

func conflictingCandidate(items []ProjectCandidate, project string) bool {
	return slices.ContainsFunc(items, func(candidate ProjectCandidate) bool { return candidate.ID != project })
}

func (result *ProjectResolution) conflict(sets ...[]ProjectCandidate) {
	result.Status, result.RequiredAction, result.Reason = "binding_conflict", "confirm_rebind", "BINDING_CONFLICT"
	result.SelectedProject, result.Workspaces, result.SuggestedWorkspace = nil, nil, nil
	result.Candidates = result.Candidates[:0]
	seen := make(map[string]bool)
	for _, candidates := range sets {
		for _, candidate := range candidates {
			if !seen[candidate.ID] && len(result.Candidates) < 100 {
				seen[candidate.ID] = true
				result.Candidates = append(result.Candidates, candidate)
			}
		}
	}
}

func (s *Service) exactProjectCandidates(ctx context.Context, query sessionQuery, actor Actor, hints ResolveHints) ([]ProjectCandidate, error) {
	manifestIDs := make([]string, 0, 2)
	for _, id := range []string{hints.ManifestID, hints.EmptyProjectManifestID} {
		if id != "" {
			manifestIDs = append(manifestIDs, id)
		}
	}
	candidates := []ProjectCandidate{}
	if len(manifestIDs) > 0 {
		visible, err := queryProjectCandidates(ctx, query, actor, `EXISTS (SELECT 1 FROM project_identities i
			JOIN project_revision_manifests r ON (r.tenant_id,r.project_id,r.id)=(i.tenant_id,i.project_id,i.evidence_ref)
			WHERE i.tenant_id=p.tenant_id AND i.project_id=p.id AND i.kind='platform_manifest'
			AND i.issuer_namespace='runisle' AND i.issuer_instance='registry' AND i.evidence_ref=ANY($4::text[])
			AND i.revoked_at IS NULL AND (i.expires_at IS NULL OR i.expires_at>now()))`, "strong", "registered_manifest", manifestIDs)
		if err != nil {
			return nil, err
		}
		candidates = append(candidates, visible...)
	}
	if len(hints.IdentityHints) > 0 {
		var origins []string
		if s.repositoryProbe != nil {
			for origin, allowed := range s.repositoryProbe.origins {
				if allowed {
					origins = append(origins, origin)
				}
			}
		}
		visible, err := queryProjectCandidates(ctx, query, actor, `EXISTS (SELECT 1 FROM project_identities i
			JOIN jsonb_to_recordset($4::jsonb) AS h(kind text,issuer text,proof_ref text,credential_free_fingerprint text)
				ON (h.kind,h.issuer)=(i.kind,i.issuer_namespace)
				AND h.credential_free_fingerprint='sha256:'||encode(i.identity_key_hash,'hex')
			WHERE i.tenant_id=p.tenant_id AND i.project_id=p.id AND i.kind NOT IN ('local_connector','external_application') AND i.issuer_instance NOT IN ('signed_manifest','signed_suite_registry') AND i.revoked_at IS NULL
			AND (i.expires_at IS NULL OR i.expires_at>now())
			AND (i.issuer_instance<>'admin_mapping' OR EXISTS(
			 SELECT 1 FROM repository_aliases a WHERE (a.tenant_id,a.project_id,a.identity_id)=(i.tenant_id,i.project_id,i.id)
			 AND a.origin=ANY($5::text[]) AND a.superseded_at IS NULL AND a.conflict_at IS NULL AND a.expires_at>clock_timestamp()))
			AND (i.evidence_ref=h.proof_ref OR i.kind='git_repository' AND EXISTS (
				SELECT 1 FROM project_identities proof JOIN projects p ON (p.tenant_id,p.id)=(proof.tenant_id,proof.project_id)
				WHERE (proof.tenant_id,proof.kind,proof.issuer_namespace,proof.issuer_instance,proof.identity_key_hash)=
					(i.tenant_id,i.kind,i.issuer_namespace,i.issuer_instance,i.identity_key_hash)
				AND proof.evidence_ref=h.proof_ref AND proof.revoked_at IS NULL AND (proof.expires_at IS NULL OR proof.expires_at>now())
				AND (proof.issuer_instance<>'admin_mapping' OR EXISTS(
				 SELECT 1 FROM repository_aliases a WHERE (a.tenant_id,a.project_id,a.identity_id)=(proof.tenant_id,proof.project_id,proof.id)
				 AND a.origin=ANY($5::text[]) AND a.superseded_at IS NULL AND a.conflict_at IS NULL AND a.expires_at>clock_timestamp()))
				AND p.state='active' AND `+readProjectPermission+`)))`, "strong", "registered_identity", hints.IdentityHints, origins)
		if err != nil {
			return nil, err
		}
		for _, candidate := range visible {
			if !slices.ContainsFunc(candidates, func(item ProjectCandidate) bool { return item.ID == candidate.ID }) {
				candidates = append(candidates, candidate)
			}
		}
	}
	if hints.verifiedConnectorProject != "" {
		visible, err := queryProjectCandidates(ctx, query, actor, `p.id=$4`, "strong", "local_connector", hints.verifiedConnectorProject)
		if err != nil {
			return nil, err
		}
		if len(visible) != 1 {
			return nil, LocalSourceUnavailable()
		}
		for i, item := range candidates {
			if item.ID == visible[0].ID {
				candidates = append(candidates[:i], candidates[i+1:]...)
				break
			}
		}
		candidates = append([]ProjectCandidate{visible[0]}, candidates...)
	}
	if hints.RepositoryID != "" {
		visible, err := queryProjectCandidates(ctx, query, actor, `EXISTS (SELECT 1 FROM project_repositories r
			WHERE r.tenant_id=p.tenant_id AND r.project_id=p.id AND r.id=$4)`,
			"strong", "registered_repository", hints.RepositoryID)
		if err != nil {
			return nil, err
		}
		for _, candidate := range visible {
			if !slices.ContainsFunc(candidates, func(item ProjectCandidate) bool { return item.ID == candidate.ID }) {
				candidates = append(candidates, candidate)
			}
		}
	}
	return candidates, nil
}

func weakProjectCandidates(ctx context.Context, query sessionQuery, actor Actor, name, kind string) ([]ProjectCandidate, error) {
	if name == "" {
		return []ProjectCandidate{}, nil
	}
	return queryProjectCandidates(ctx, query, actor, `lower(p.name)=lower($4) AND ($5='' OR p.kind=$5)`, "weak", "project_name", name, kind)
}

func queryProjectCandidates(ctx context.Context, query sessionQuery, actor Actor, filter, strength, evidence string, values ...any) ([]ProjectCandidate, error) {
	rows, err := query.Query(ctx, `SELECT p.id,p.name FROM projects p WHERE p.tenant_id=$1 AND p.state='active' AND `+readProjectPermission+
		` AND `+filter+` ORDER BY p.id LIMIT 100`, append([]any{actor.TenantID, actor.UserID, actor.Role}, values...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]ProjectCandidate, 0)
	for rows.Next() {
		p := ProjectCandidate{Strength: strength, Evidence: []string{evidence}}
		if err := rows.Scan(&p.ID, &p.Name); err != nil {
			return nil, err
		}
		items = append(items, p)
	}
	return items, rows.Err()
}

func (s *Service) workspaceCandidates(ctx context.Context, query sessionQuery, actor Actor, project string) ([]WorkspaceCandidate, *string, error) {
	page, err := listWorkspaces(ctx, query, actor, project, "", "", 100)
	if err != nil {
		return nil, nil, err
	}
	items := make([]WorkspaceCandidate, 0, len(page.Items))
	for _, w := range page.Items {
		scope := "host_local"
		if w.DurabilityScope != nil {
			scope = *w.DurabilityScope
		}
		entry := WorkspaceCandidate{ID: w.ID, ProjectID: w.ProjectID, RevisionID: w.BaseRevisionID, Available: w.WriterID == nil,
			Generation: w.CurrentGeneration, CheckpointGeneration: w.CheckpointGeneration, DirtyState: w.DirtyState,
			SaveState: w.SaveState, Durability: w.Durability, DurabilityScope: scope}
		if !entry.Available {
			entry.Reason = "WORKSPACE_BUSY"
		}
		items = append(items, entry)
	}
	if len(items) == 1 && items[0].Available {
		items[0].Suggested = true
		return items, &items[0].ID, nil
	}
	return items, nil, nil
}
