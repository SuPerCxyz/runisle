package platform

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

const (
	e2bHibernateOperation = "sandbox.hibernate_e2b"
	e2bResumeOperation    = "sandbox.resume_e2b"
	e2bPolicyOperation    = "sandbox.policy_e2b"
	e2bDeadlineSyncWindow = 3 * time.Second
)

func e2bLifecycleOperation(kind string) bool {
	return kind == e2bHibernateOperation || kind == e2bResumeOperation
}

func e2bResumedIncarnation(job *claim, result runtimeResult) string {
	if !result.E2BResumed || result.Problem != nil {
		return ""
	}
	return "inc_" + strings.TrimPrefix(job.ID, "op_")
}

func (s *Service) HasE2BLifecycle(actor Actor) bool {
	return slices.ContainsFunc(s.tenantRuntimes(actor.TenantID), func(config RuntimeBinding) bool {
		_, ok := config.Provider.(runtime.E2BLifecycle)
		return ok && config.Provider.Kind() == runtime.E2BKind
	})
}

func e2bTransition(b sandboxRecord, action, mode string) (string, error) {
	switch action {
	case "pause", "hibernate":
		if err := b.canExecute(); err != nil {
			return "", err
		}
		return e2bHibernateOperation, nil
	case "resume", "unhibernate":
		if mode == "resident" {
			return "", Unsupported("E2B does not provide resident pause or resume.")
		}
		if !time.Now().Before(b.accessDeadline()) || b.ProviderPausedAt != nil && !time.Now().Before(*b.ProviderPausedAt) {
			return "", conflicts("EXPIRED", "The sandbox runtime or retained snapshot deadline elapsed.")
		}
		if b.State != "HIBERNATED" || b.Readiness.ProviderPauseMode == nil || *b.Readiness.ProviderPauseMode != "full" {
			return "", conflicts("INVALID_STATE", "The E2B sandbox does not have a confirmed full memory snapshot.")
		}
		return e2bResumeOperation, nil
	default:
		return "", Unsupported("This E2B lifecycle operation is unavailable.")
	}
}

func prepareE2BLifecycle(ctx context.Context, tx pgx.Tx, actor Actor, job *claim, work *runtimeWork) error {
	b := work.Sandbox
	if err := tx.QueryRow(ctx, `SELECT provider_dispatched FROM operations WHERE tenant_id=$1 AND id=$2`, actor.TenantID, job.ID).
		Scan(&work.LifecycleDispatched); err != nil {
		return err
	}
	if work.LifecycleDispatched || work.Cancelled {
		return nil
	}
	action, transition, desired := "hibernate", "HIBERNATING", "HIBERNATED"
	if job.Kind == e2bResumeOperation {
		action, transition, desired = "unhibernate", "RESUMING", "RUNNING"
	}
	if _, err := e2bTransition(b, action, ""); err != nil {
		return err
	}
	if job.Kind == e2bResumeOperation && b.WorkspaceID != nil {
		if err := b.verifyWorkspaceFence(ctx, tx, actor, false); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `UPDATE operations SET provider_dispatched=true WHERE tenant_id=$1 AND id=$2`, actor.TenantID, job.ID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET state=$3,desired_state=$4,guest_agent_ready=false,build_verified=false,
		environment_tools_ready=false,version=version+1 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, b.ID, transition, desired)
	work.Dispatch, work.LifecycleDispatched = err == nil, err == nil
	return err
}

func e2bLifecycleResult(ctx context.Context, provider runtime.Provider, job *claim, work runtimeWork) runtimeResult {
	if work.Cancelled && !work.LifecycleDispatched {
		return runtimeResult{Cancelled: true}
	}
	lifecycle, ok := provider.(runtime.E2BLifecycle)
	if !ok {
		return runtimeResult{Problem: Unsupported("E2B lifecycle is unavailable for this runtime instance.")}
	}
	b, ref := work.Sandbox, work.Sandbox.ref()
	hibernating := job.Kind == e2bHibernateOperation
	var observed runtime.Instance
	var err error
	if work.Dispatch {
		if hibernating {
			observed, err = lifecycle.HibernateMemory(ctx, ref)
		} else {
			observed, err = lifecycle.ResumeMemory(ctx, ref, b.resumeDeadline())
		}
	} else {
		observed, err = provider.Get(ctx, ref)
	}
	if hibernating && err == nil && observed.State == "paused" && observed.MemoryReady {
		return runtimeResult{State: "HIBERNATED", Desired: "HIBERNATED", Observed: observed}
	}
	if !hibernating && err == nil && observed.State == "running" {
		result := observeRuntime(ctx, provider, b, ref)
		if result.Problem == nil && result.Readiness.GuestAgentReady && result.Readiness.BuildVerified {
			result.Desired, result.E2BResumed = "RUNNING", true
			return result
		}
	}
	if work.Dispatch && err != nil && (!runtime.IsUncertain(err) || runtime.WasNotDispatched(err)) {
		result := observeRuntime(ctx, provider, b, ref)
		if hibernating && result.State == "RUNNING" || !hibernating && result.State == "HIBERNATED" {
			result.Desired, result.Problem = result.State, runtimeProblem(err)
			result.Problem.Retryable = false
			return result
		}
	}
	if observed.State == "paused" && observed.PauseMode != "" && !observed.MemoryReady {
		return runtimeResult{State: "HIBERNATED", Desired: "HIBERNATED", Observed: observed,
			Problem: conflicts("PROVIDER_MEMORY_UNAVAILABLE", "E2B has a paused sandbox without resumable Guest memory.")}
	}
	if hibernating {
		return interruptedLifecycle("HIBERNATING", "HIBERNATED")
	}
	return interruptedLifecycle("RESUMING", "RUNNING")
}

type e2bPolicy struct {
	RuntimeBudget bool            `json:"runtime_budget,omitempty"`
	HardDeadline  *time.Time      `json:"hard_expires_at,omitempty"`
	Retention     json.RawMessage `json:"paused_retention_seconds,omitempty"`
}

func DecodeE2BPolicy(fields map[string]any) (policy e2bPolicy, err error) {
	if len(fields) == 0 {
		return policy, Invalid("Provide at least one E2B lifecycle policy field.")
	}
	for key, value := range fields {
		switch key {
		case "hard_expires_at":
			text, _ := value.(string)
			deadline, err := time.Parse(time.RFC3339Nano, text)
			if err != nil {
				return policy, Invalid("A concrete hard expiration is required.")
			}
			value := deadline.UTC()
			policy.HardDeadline = &value
		case "paused_retention_seconds":
			if value == nil {
				policy.Retention = json.RawMessage("null")
				continue
			}
			var seconds float64
			switch wire := value.(type) {
			case json.Number:
				seconds, _ = wire.Float64()
			case float64:
				seconds = wire
			}
			if seconds < 3600 || seconds > 315360000 || seconds != float64(int64(seconds)) {
				return policy, Invalid("E2B paused retention must be null or between 3,600 and 315,360,000 seconds.")
			}
			policy.Retention, err = json.Marshal(int64(seconds))
			if err != nil {
				return policy, err
			}
		default:
			return policy, Unsupported("This lifecycle policy field is unavailable for E2B.")
		}
	}
	return policy, nil
}

func e2bPolicyResult(ctx context.Context, provider runtime.Provider, work runtimeWork) runtimeResult {
	lifecycle, ok := provider.(runtime.E2BLifecycle)
	if !ok || work.Payload.E2BPolicy == nil {
		return runtimeResult{Problem: Unsupported("E2B lifecycle policy is unavailable for this runtime instance.")}
	}
	b, policy := work.Sandbox, work.Payload.E2BPolicy
	if b.State == "RUNNING" {
		var err error
		if policy.RuntimeBudget {
			setter, ok := provider.(runtime.E2BRunningDeadline)
			if !ok {
				return runtimeResult{Problem: Unsupported("The owning runtime cannot update the cumulative runtime deadline.")}
			}
			_, err = setter.SetRunningDeadline(ctx, b.ref(), b.providerDeadline())
		} else if policy.HardDeadline != nil {
			_, err = lifecycle.ShortenDeadline(ctx, b.ref(), b.providerDeadline())
		}
		if err != nil {
			return runtimeResult{Problem: runtimeProblem(err)}
		}
	}
	if !work.Cancelled && len(policy.Retention) > 0 {
		var seconds *int64
		if err := json.Unmarshal(policy.Retention, &seconds); err != nil {
			return runtimeResult{Problem: Invalid("The persisted E2B paused retention is invalid.")}
		}
		if _, err := lifecycle.SetPausedRetention(ctx, b.ref(), seconds); err != nil {
			return runtimeResult{Problem: runtimeProblem(err)}
		}
	}
	result := observeRuntime(ctx, provider, b, b.ref())
	result.Cancelled = work.Cancelled
	return result
}
