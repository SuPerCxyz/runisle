package platform

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

// A target in session.open chooses the runner's workspace profile. It
// grants no test action, route, endpoint access, browser, or secret.
func sessionTarget(ctx context.Context, tx pgx.Tx, a Actor, project string, intent EnvironmentContext) (*testTarget, error) {
	if intent.Role != "test_runner" || intent.TaskKind != "e2e" || intent.Scope.Kind != "source" {
		return nil, nil
	}
	target, err := scanTestTarget(tx.QueryRow(ctx, `SELECT `+testTargetFields+testTargetRevisions+
		` WHERE t.tenant_id=$1 AND t.project_id=$2 AND t.id=$3 AND t.state='active' FOR SHARE OF t`, a.TenantID, project, intent.TargetID))
	if sessionNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(target.Spec.Secrets) != 0 {
		return nil, nil
	}
	return &target, nil
}

func targetSessionImage(binding RuntimeBinding, image environmentImageRecord) bool {
	_, network := binding.Provider.(runtime.GuestNetwork)
	for key := range image.Details {
		if strings.HasPrefix(key, "browser:") {
			return false
		}
	}
	return network && binding.Provider.Kind() == runtime.NativeKind && !binding.managedImage &&
		binding.CatalogArtifact.Kind == "firecracker" && image.Details["native_suite_runner"] == "" &&
		image.Details["native_browser_artifacts"] == "" && image.Details["native_browser_origin"] == ""
}

func isolatedTargetOrigin(origin string) bool {
	authority := strings.TrimSuffix(origin, "/")
	portText, ok := strings.CutPrefix(authority, "http://127.0.0.1:")
	port, err := strconv.ParseUint(portText, 10, 16)
	return ok && err == nil && port >= 1024 && strconv.FormatUint(port, 10) == portText
}

// Return the digest of an existing deployment approval, never caller-provided
// proof. Browser provider probes and grants are independently versioned.
func (s *Service) sessionTargetProof(ctx context.Context, q queryRow, tenant string, target testTarget, binding RuntimeBinding) (string, time.Time, error) {
	if target.State != "active" || len(target.Spec.Secrets) > 0 || target.Spec.NetworkPolicy == "" {
		return "", time.Time{}, nil
	}
	switch target.Spec.Kind {
	case "sandbox_service":
		if target.Spec.NetworkPolicy == binding.NativePlaywrightPolicy && target.Spec.ComponentKey != "" && len(target.Spec.Origins) == 1 &&
			isolatedTargetOrigin(target.Spec.Origins[0]) {
			proof, err := contentDigest([]string{"native-loopback", tenant, binding.InstanceID, binding.NativePlaywrightPolicy, target.Digest})
			return proof, time.Time{}, err
		}
	case "external_url":
		var candidates []browserProvider
		for _, p := range s.browserProviders {
			if p.config.TenantID == tenant && p.authorizes(target) {
				candidates = append(candidates, p)
			}
		}
		slices.SortFunc(candidates, func(a, b browserProvider) int { return strings.Compare(a.digest, b.digest) })
		for _, p := range candidates {
			probe, err := currentBrowserProbe(ctx, q, p, true)
			if err != nil {
				return "", time.Time{}, err
			}
			if probe.State == "verified" && probe.ExpiresAt.After(time.Now()) {
				proof, err := contentDigest([]string{"browser-provider", tenant, p.digest, probe.ID, target.Digest})
				return proof, probe.ExpiresAt, err
			}
		}
	}
	return "", time.Time{}, nil
}

func checkSessionTargetOwner(ctx context.Context, q queryRow, a Actor, plan environmentPlanRecord, session, workspace string) error {
	reject := conflicts("TEST_RUN_MANAGED", "Start target-bound test plans through their authorized TestRun.")
	if session == "" || plan.Constraints.TargetSession != session || plan.Constraints.TargetProof == "" || workspace == "" || valueOrEmpty(plan.WorkspaceID) != workspace ||
		plan.Context.Role != "test_runner" || plan.Context.TaskKind != "e2e" || plan.Context.Scope.Kind != "source" || plan.BindingID == nil || plan.Context.TargetID == "" {
		return reject
	}
	var allowed bool
	err := q.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM business_sessions s
      JOIN session_environment_plans ep ON (ep.tenant_id,ep.session_id)=(s.tenant_id,s.id)
      JOIN session_workspaces sw ON (sw.tenant_id,sw.session_id,sw.project_id)=(ep.tenant_id,ep.session_id,ep.project_id)
      JOIN workspaces w ON (w.tenant_id,w.project_id,w.id)=(sw.tenant_id,sw.project_id,sw.workspace_id)
      JOIN session_project_bindings b ON (b.tenant_id,b.session_id,b.project_id)=(ep.tenant_id,ep.session_id,ep.project_id)
      WHERE s.tenant_id=$1 AND s.principal_id=$2 AND s.id=$3 AND s.state='active' AND ep.project_id=$4 AND ep.plan_id=$5
      AND w.id=$6 AND w.private_owner_id=$2 AND b.ended_at IS NULL)`,
		a.TenantID, a.UserID, session, plan.ProjectID, plan.ID, workspace).Scan(&allowed)
	if err != nil {
		return err
	}
	if !allowed {
		return reject
	}
	return nil
}

func (s *Service) checkTargetReplay(ctx context.Context, actor Actor, out SessionOpening, planID string) (SessionOpening, error) {
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		current, err := currentActor(ctx, tx, actor)
		if err != nil {
			return err
		}
		plan, err := readEnvironmentPlan(ctx, tx, current, planID)
		if err != nil {
			return err
		}
		if err = authorizeProject(ctx, tx, current, plan.ProjectID, " FOR SHARE"); err != nil {
			return err
		}
		if len(out.WorkspaceIDs) != 1 {
			return NotFound()
		}
		if err = checkSessionTargetOwner(ctx, tx, current, plan, out.ID, out.WorkspaceIDs[0]); err != nil {
			return err
		}
		_, err = s.validateExecutablePlan(ctx, tx, current, plan, true)
		return err
	})
	if err == nil {
		return out, nil
	}
	var issue *Error
	if errors.As(err, &issue) && (issue.Code == "PLAN_STALE" || issue.Code == "TEST_RUN_MANAGED" || issue.Code == "FORBIDDEN" || issue.Code == "NOT_FOUND") {
		out.GuestAgentReady, out.ImageReady, out.ToolsReady, out.WorkspaceReady = false, false, false, false
		out.PlanID, out.SandboxID, out.OperationID, out.TemplateRevisionID, out.RuntimeInstanceID = nil, nil, nil, nil, nil
		out.setEnvironment(environmentUnresolved("needs_revalidation", "revalidate", "The target, environment or session authorization changed. Reopen with a currently approved binding."))
		return out, nil
	}
	return SessionOpening{}, err
}
