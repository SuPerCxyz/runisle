package platform

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

const (
	maxRuntimeReason    = "max_runtime_seconds"
	idleTimeoutReason   = "idle_timeout_seconds"
	maxLifecycleSeconds = 315360000
)

type SandboxRuntimeBudget struct {
	InactivityAvailable   bool       `json:"inactivity_policy_available"`
	InactivityEnabled     bool       `json:"inactivity_policy_enabled"`
	CanManageInactivity   bool       `json:"can_manage_inactivity"`
	IdleShutdownSeconds   *int64     `json:"idle_shutdown_seconds"`
	IdleDeleteSeconds     *int64     `json:"idle_delete_seconds"`
	IdleShutdownAt        *time.Time `json:"idle_shutdown_at"`
	IdleDeleteAt          *time.Time `json:"idle_delete_at"`
	AbsoluteLimitAt       *time.Time `json:"absolute_limit_at"`
	ServerTime            time.Time  `json:"server_time"`
	ActiveExecution       bool       `json:"active_execution"`
	MaxRuntimeSeconds     *int64     `json:"max_runtime_seconds"`
	IdleTimeoutSeconds    *int64     `json:"idle_timeout_seconds"`
	IdleAction            *string    `json:"idle_action"`
	RunningElapsedSeconds float64    `json:"running_elapsed_seconds"`
	RuntimeLimitAt        *time.Time `json:"runtime_limit_at"`
	IdleDeadlineAt        *time.Time `json:"idle_deadline_at"`
	LastActivityAt        *time.Time `json:"last_activity_at"`
}

func lifecycleSeconds(value any) (json.RawMessage, error) {
	if value == nil {
		return json.RawMessage("null"), nil
	}
	encoded, err := json.Marshal(value)
	var seconds float64
	if err != nil || json.Unmarshal(encoded, &seconds) != nil || seconds < 1 || seconds > maxLifecycleSeconds ||
		seconds != float64(int64(seconds)) {
		return nil, Invalid("Runtime and idle durations must be null or integers between 1 and 315,360,000 seconds.")
	}
	return json.Marshal(int64(seconds))
}

func (p SandboxLifecyclePolicy) runtimeSettings(existing SandboxRuntimeBudget) (SandboxRuntimeBudget, error) {
	for _, setting := range []struct {
		value  json.RawMessage
		target **int64
	}{
		{p.MaxRuntime, &existing.MaxRuntimeSeconds},
		{p.IdleTimeout, &existing.IdleTimeoutSeconds},
	} {
		if len(setting.value) == 0 {
			continue
		}
		var seconds *int64
		if json.Unmarshal(setting.value, &seconds) != nil {
			return existing, Invalid("Invalid lifecycle duration.")
		}
		*setting.target = seconds
	}
	if p.IdleAction != nil {
		existing.IdleAction = p.IdleAction
	}
	return existing, nil
}

func idleActions(provider runtime.Provider, workspace bool) []string {
	actions := []string{"delete"}
	if provider.Kind() == runtime.E2BKind {
		if _, ok := provider.(runtime.E2BLifecycle); ok {
			actions = append(actions, "pause", "hibernate")
		}
		return actions
	}
	if lifecycle, ok := provider.(runtime.ResidentLifecycle); ok && lifecycle.AllowsResidentPause() {
		actions = append(actions, "pause")
	}
	if lifecycle, ok := provider.(runtime.NativeSnapshotLifecycle); ok && lifecycle.AllowsFullSnapshot() && !workspace {
		actions = append(actions, "hibernate")
	}
	if lifecycle, ok := provider.(runtime.GracefulStopper); ok && lifecycle.AllowsGracefulStop() {
		actions = append(actions, "stop")
	}
	return actions
}

func validateRuntimeBudget(budget SandboxRuntimeBudget, provider runtime.Provider, workspace bool) error {
	for _, duration := range []*int64{budget.MaxRuntimeSeconds, budget.IdleTimeoutSeconds} {
		if duration != nil && (*duration < 1 || *duration > maxLifecycleSeconds) {
			return Invalid("Runtime and idle durations must be null or integers between 1 and 315,360,000 seconds.")
		}
	}
	action := valueOrEmpty(budget.IdleAction)
	if budget.IdleTimeoutSeconds == nil {
		return nil
	}
	if action == "" {
		return Invalid("Choose an idle action when setting an idle timeout.")
	}
	if action != "" && !slices.Contains(idleActions(provider, workspace), action) {
		return Unsupported("The selected idle action is unavailable on the owning runtime with this workspace configuration.")
	}
	return nil
}

func recordSandboxActivity(ctx context.Context, tx pgx.Tx, tenant, sandbox string, bumpVersion bool) error {
	_, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET last_activity_at=clock_timestamp(),
		version=version+CASE WHEN $3 THEN 1 ELSE 0 END WHERE tenant_id=$1 AND id=$2`, tenant, sandbox, bumpVersion)
	return err
}

func (b sandboxRecord) activityDeadline() time.Time {
	deadline := b.accessDeadline()
	if end := b.Readiness.ProviderEndAt; end != nil && end.Before(deadline) {
		return *end
	}
	return deadline
}

func (b sandboxRecord) providerDeadline() time.Time {
	if b.Budget.RuntimeLimitAt != nil {
		return minDeadline(b.HardExpiresAt, *b.Budget.RuntimeLimitAt)
	}
	return b.HardExpiresAt
}

func (b sandboxRecord) resumeDeadline() time.Time {
	deadline := b.providerDeadline()
	if b.Budget.RuntimeLimitAt != nil {
		return deadline
	}
	if b.Budget.MaxRuntimeSeconds != nil {
		remaining := time.Duration(*b.Budget.MaxRuntimeSeconds*1000000-b.RunningElapsedUS) * time.Microsecond
		deadline = minDeadline(deadline, time.Now().Add(remaining))
	}
	return deadline
}

func sameOptional[T comparable](a, b *T) bool {
	return a == nil && b == nil || a != nil && b != nil && *a == *b
}

func minDeadline(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

// ExtendSandboxTTL increases a finite running budget. It never changes the
// absolute deadline, scheduled deletion, idle activity or elapsed runtime.
func (s *Service) ExtendSandboxTTL(ctx context.Context, cmd Command, id string, version, seconds int) (Sandbox, error) {
	if !ValidID(id) || seconds < 1 || seconds > maxLifecycleSeconds {
		return Sandbox{}, Invalid("Specify a sandbox and a positive duration up to 315,360,000 seconds.")
	}
	return mutate(ctx, s, cmd, "sandbox.extend_ttl", []any{id, version, seconds},
		func(tx pgx.Tx, actor Actor) error { return authorizeSandboxWrite(ctx, tx, actor, id, nil) },
		func(tx pgx.Tx, actor Actor) (Sandbox, error) {
			b, err := readSandbox(ctx, tx, actor, id, true)
			if err != nil {
				return Sandbox{}, err
			}
			if b.Version != version {
				return Sandbox{}, StaleVersion()
			}
			if err := runtimeBusy(ctx, tx, actor, b); err != nil {
				return Sandbox{}, err
			}
			if err := b.canExecute(); err != nil {
				return Sandbox{}, err
			}
			if b.Budget.MaxRuntimeSeconds == nil || b.Budget.RuntimeLimitAt == nil {
				return Sandbox{}, conflicts("NO_RUNNING_LIMIT", "Set a finite running budget before extending it.")
			}
			if _, err := s.providerFor(actor, b); err != nil {
				return Sandbox{}, err
			}
			newLimit := *b.Budget.MaxRuntimeSeconds + int64(seconds)
			target := b.Budget.RuntimeLimitAt.Add(time.Duration(seconds) * time.Second)
			if newLimit > maxLifecycleSeconds || target.After(b.absoluteDeadline()) {
				return Sandbox{}, conflicts("DEADLINE_EXCEEDED", "The requested running time exceeds the hard deadline or scheduled deletion.")
			}
			var operation *string
			state := "applied"
			if b.ProviderKind == runtime.E2BKind {
				if time.Until(b.activityDeadline()) < e2bDeadlineSyncWindow {
					return Sandbox{}, conflicts("EXPIRED", "The upstream deadline is too close to synchronize the extension.")
				}
				op, err := s.enqueueE2BPolicy(ctx, tx, cmd, actor, b, e2bPolicy{RuntimeBudget: true})
				if err != nil {
					return Sandbox{}, err
				}
				operation, state = &op, "pending"
			}
			tag, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET max_runtime_seconds=$3,version=version+1,
				active_operation_id=coalesce($4,active_operation_id) WHERE tenant_id=$1 AND id=$2 AND state='RUNNING'
				AND desired_state='RUNNING' AND least(hard_expires_at,delete_at,runtime_limit_at,provider_end_at)>clock_timestamp()`,
				actor.TenantID, id, newLimit, operation)
			if err != nil {
				return Sandbox{}, err
			}
			if tag.RowsAffected() != 1 {
				return Sandbox{}, conflicts("EXPIRED", "The running sandbox can no longer be extended.")
			}
			updated, err := readSandbox(ctx, tx, actor, id, false)
			if err != nil {
				return Sandbox{}, err
			}
			return updated.visible(), record(ctx, tx, cmd, &b.ProjectID, operation, "sandbox.extend_ttl", id, state)
		})
}
