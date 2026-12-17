package platform

import (
	"context"
	"encoding/json"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/runtime"
)

const (
	hardExpiryReason   = "hard_expires_at"
	scheduledDelete    = "delete_at"
	expiryWarningEvent = "sandbox.expiration_warning"
)

type SandboxLifecyclePolicy struct {
	InactivitySettings
	e2bPolicy
	DeleteAt               json.RawMessage `json:"delete_at,omitempty"`
	CheckpointBeforeDelete *bool           `json:"checkpoint_before_delete,omitempty"`
	WarningBefore          *int            `json:"warning_before_seconds,omitempty"`
	MaxRuntime             json.RawMessage `json:"max_runtime_seconds,omitempty"`
	IdleTimeout            json.RawMessage `json:"idle_timeout_seconds,omitempty"`
	IdleAction             *string         `json:"idle_action,omitempty"`
}

func DecodeSandboxLifecyclePolicy(fields map[string]any) (SandboxLifecyclePolicy, error) {
	policy := SandboxLifecyclePolicy{}
	external := make(map[string]any, len(fields))
	for key, value := range fields {
		switch key {
		case "max_runtime_seconds", "idle_timeout_seconds", "idle_shutdown_seconds", "idle_delete_seconds":
			seconds, err := lifecycleSeconds(value)
			if err != nil {
				return policy, err
			}
			if key == "idle_shutdown_seconds" {
				policy.Shutdown = seconds
			} else if key == "idle_delete_seconds" {
				policy.Delete = seconds
			} else if key == "max_runtime_seconds" {
				policy.MaxRuntime = seconds
			} else {
				policy.IdleTimeout = seconds
			}
		case "idle_action":
			action, ok := value.(string)
			if !ok || action != "pause" && action != "hibernate" && action != "stop" && action != "delete" {
				return policy, Invalid("The idle action must be pause, hibernate, stop or delete.")
			}
			policy.IdleAction = &action
		case "delete_at":
			when, err := decodeDeletionDate(value)
			if err != nil {
				return policy, err
			}
			if policy.DeleteAt, err = json.Marshal(when); err != nil {
				return policy, err
			}
		case "checkpoint_before_delete":
			enabled, ok := value.(bool)
			if !ok {
				return policy, Invalid("checkpoint_before_delete must be a boolean.")
			}
			policy.CheckpointBeforeDelete = &enabled
		case "warning_before_seconds":
			seconds := float64(-1)
			switch number := value.(type) {
			case float64:
				seconds = number
			case json.Number:
				if parsed, err := number.Float64(); err == nil {
					seconds = parsed
				}
			}
			if seconds < 0 || seconds > 86400 || seconds != float64(int(seconds)) {
				return policy, Invalid("A warning must be between zero and 86,400 seconds.")
			}
			value := int(seconds)
			policy.WarningBefore = &value
		default:
			external[key] = value
		}
	}
	if policy.set() && (policy.IdleAction != nil || policy.IdleTimeout != nil) {
		return policy, Invalid("Cannot combine legacy idle actions with independent inactivity timers.")
	}
	if len(external) == 0 && (policy.set() || policy.CheckpointBeforeDelete != nil || policy.DeleteAt != nil || policy.WarningBefore != nil || policy.MaxRuntime != nil || policy.IdleTimeout != nil || policy.IdleAction != nil) {
		return policy, nil
	}
	var err error
	policy.e2bPolicy, err = DecodeE2BPolicy(external)
	return policy, err
}

func decodeDeletionDate(value any) (*time.Time, error) {
	if value == nil {
		return nil, nil
	}
	text, ok := value.(string)
	deadline, err := time.Parse(time.RFC3339Nano, text)
	if !ok || err != nil {
		return nil, Invalid("Scheduled deletion must be a timestamp or null.")
	}
	normalized := deadline.UTC().Truncate(time.Microsecond)
	return &normalized, nil
}

func (b sandboxRecord) accessDeadline() time.Time {
	deadline := b.absoluteDeadline()
	if b.Budget.RuntimeLimitAt != nil {
		deadline = minDeadline(deadline, *b.Budget.RuntimeLimitAt)
	}
	return deadline
}

func (b sandboxRecord) absoluteDeadline() time.Time {
	if b.Readiness.DeleteAt != nil {
		return minDeadline(b.HardExpiresAt, *b.Readiness.DeleteAt)
	}
	return b.HardExpiresAt
}

func (s *Service) SetSandboxLifecyclePolicy(ctx context.Context, cmd Command, id string, policy SandboxLifecyclePolicy, version int) (Sandbox, error) {
	var deleteAt *time.Time
	if policy.DeleteAt != nil {
		if err := json.Unmarshal(policy.DeleteAt, &deleteAt); err != nil {
			return Sandbox{}, Invalid("Invalid scheduled deletion time.")
		}
	}
	return mutate(ctx, s, cmd, "sandbox.lifecycle_policy", []any{id, policy, version},
		func(tx pgx.Tx, actor Actor) error {
			if err := authorizeSandboxWrite(ctx, tx, actor, id, cmd.test); err != nil {
				return err
			}
			if policy.DeleteAt != nil {
				return requireAdmin(tx, actor)
			}
			return nil
		}, func(tx pgx.Tx, actor Actor) (Sandbox, error) {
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
			if b.State == "DELETED" || b.Readiness.DesiredState == "DELETED" {
				return Sandbox{}, conflicts("INVALID_STATE", "The sandbox is already being deleted or has been deleted.")
			}
			now := time.Now()
			if b.idleDeletionDue(now) || b.Readiness.DeleteAt != nil && !now.Before(*b.Readiness.DeleteAt) {
				return Sandbox{}, conflicts("EXPIRED", "The scheduled deletion time has already elapsed.")
			}
			if deleteAt != nil && !deleteAt.After(now) {
				return Sandbox{}, Invalid("Schedule deletion in the future or send an explicit delete request.")
			}
			budgetUpdate := policy.set() || policy.MaxRuntime != nil || policy.IdleTimeout != nil || policy.IdleAction != nil
			budget, err := policy.updatedBudget(b.Budget)
			if err != nil {
				return Sandbox{}, err
			}
			if budgetUpdate {
				provider, err := s.providerFor(actor, b)
				if err != nil {
					return Sandbox{}, err
				}
				if (policy.set() || policy.IdleAction != nil || policy.IdleTimeout != nil) &&
					(valueOrEmpty(budget.IdleAction) == "delete" || valueOrEmpty(b.Budget.IdleAction) == "delete") {
					if err := requireAdmin(tx, actor); err != nil {
						return Sandbox{}, err
					}
				}
				if valueOrEmpty(budget.IdleAction) == "hibernate" || valueOrEmpty(budget.IdleAction) == "pause" {
					if err := rejectSnapshotGuest(ctx, tx, actor.TenantID, id); err != nil {
						return Sandbox{}, err
					}
				}
				if err := validateRuntimeBudget(budget, provider, b.WorkspaceID != nil); err != nil {
					return Sandbox{}, err
				}
			}
			policy.RuntimeBudget = policy.MaxRuntime != nil && b.ProviderKind == runtime.E2BKind && b.State == "RUNNING" &&
				!sameOptional(b.Budget.MaxRuntimeSeconds, budget.MaxRuntimeSeconds)
			if policy.RuntimeBudget && budget.MaxRuntimeSeconds != nil {
				remaining := time.Duration((float64(*budget.MaxRuntimeSeconds) - b.Budget.RunningElapsedSeconds) * float64(time.Second))
				if remaining < e2bDeadlineSyncWindow {
					if prior := b.Readiness.ProviderEndAt; remaining > 0 && prior != nil && prior.Before(now.Add(remaining)) {
						return Sandbox{}, conflicts("EXPIRED", "The upstream expiry is too close to extend this running budget.")
					}
					// The platform acts on near-term budgets since the provider uses second-sized timeouts.
					policy.RuntimeBudget = false
				}
			}
			var operation *string
			if policy.HardDeadline != nil || policy.Retention != nil || policy.RuntimeBudget {
				op, err := s.enqueueE2BPolicy(ctx, tx, cmd, actor, b, policy.e2bPolicy)
				if err != nil {
					return Sandbox{}, err
				}
				operation = &op
			}
			if _, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET
				hard_expires_at=COALESCE($3,hard_expires_at),active_operation_id=COALESCE($4,active_operation_id),
				delete_at=CASE WHEN $5 THEN $6::timestamptz ELSE delete_at END,
				warning_before_seconds=COALESCE($7,warning_before_seconds),checkpoint_before_delete=COALESCE($11,checkpoint_before_delete),
				max_runtime_seconds=$8,idle_timeout_seconds=$9,idle_action=$10,idle_delete_seconds=$12,inactivity_policy_enabled=CASE WHEN inactivity_owner IS NOT NULL THEN $13::boolean END,version=version+1
				WHERE tenant_id=$1 AND id=$2`, actor.TenantID, b.ID, policy.HardDeadline, operation, policy.DeleteAt != nil,
				deleteAt, policy.WarningBefore, budget.MaxRuntimeSeconds, budget.IdleTimeoutSeconds, budget.IdleAction, policy.CheckpointBeforeDelete, budget.IdleDeleteSeconds, budget.InactivityEnabled); err != nil {
				return Sandbox{}, err
			}
			updated, err := readSandbox(ctx, tx, actor, id, false)
			if err != nil {
				return Sandbox{}, err
			}
			state := "applied"
			if operation != nil {
				state = "pending"
			}
			return updated.Sandbox, record(ctx, tx, cmd, &b.ProjectID, operation, "sandbox.lifecycle_policy", id, state)
		})
}

func (s *Service) enqueueE2BPolicy(ctx context.Context, tx pgx.Tx, cmd Command, actor Actor, b sandboxRecord, policy e2bPolicy) (string, error) {
	provider, err := s.providerFor(actor, b)
	if err != nil {
		return "", err
	}
	if _, ok := provider.(runtime.E2BLifecycle); !ok || b.ProviderKind != runtime.E2BKind {
		return "", Unsupported("This runtime does not provide the requested provider policy update.")
	}
	if policy.RuntimeBudget {
		if _, ok := provider.(runtime.E2BRunningDeadline); !ok {
			return "", Unsupported("The owning runtime cannot update the cumulative runtime deadline.")
		}
	}
	if b.State != "RUNNING" && b.State != "HIBERNATED" {
		return "", conflicts("INVALID_STATE", "The E2B sandbox is not available for a lifecycle policy update.")
	}
	if !time.Now().Before(b.absoluteDeadline()) {
		return "", conflicts("EXPIRED", "The sandbox deadline elapsed.")
	}
	if policy.HardDeadline != nil {
		if policy.HardDeadline.After(b.HardExpiresAt) || time.Until(*policy.HardDeadline) < 3*time.Second {
			return "", Invalid("A hard deadline update can only shorten the deadline with at least three seconds remaining.")
		}
		if _, err := tx.Exec(ctx, `UPDATE workspaces SET writer_expires_at=LEAST(writer_expires_at,$5),version=version+1,updated_at=now()
			WHERE tenant_id=$1 AND id=$2 AND writer_lease_id=$3 AND writer_epoch=$4`, actor.TenantID, b.WorkspaceID,
			b.WorkspaceLeaseID, b.WorkspaceLeaseEpoch, *policy.HardDeadline); err != nil {
			return "", err
		}
	}
	op, err := enqueueRuntime(ctx, tx, actor, cmd, NewID("op"), b.ProjectID, b.ID, e2bPolicyOperation,
		runtimeOperation{SandboxID: b.ID, E2BPolicy: &policy})
	return op.ID, err
}

func (s *Service) scheduleExpirationWarnings(ctx context.Context, tx pgx.Tx, tenants, instances, owners []string) error {
	type warning struct {
		tenant, project, sandbox, incarnation string
		deadline                              time.Time
		reason                                string
	}
	rows, err := tx.Query(ctx, `SELECT b.tenant_id,b.project_id,b.id,b.incarnation_id,due.deadline,
			CASE WHEN due.deadline=b.delete_at THEN 'delete_at' ELSE 'hard_expires_at' END
		FROM runtime_sandboxes b
		JOIN unnest($1::text[],$2::text[],$3::text[]) AS r(tenant,instance,owner)
			ON (b.tenant_id,b.runtime_instance_id,b.provider_identity)=(r.tenant,r.instance,r.owner)
		CROSS JOIN LATERAL (SELECT CASE WHEN b.hard_expires_at>statement_timestamp() AND b.state NOT IN ('KILLED','STOPPED')
			THEN least(b.hard_expires_at,b.delete_at) ELSE b.delete_at END AS deadline) AS due
		WHERE b.warning_before_seconds>0 AND b.state<>'DELETED' AND b.desired_state<>'DELETED'
			AND due.deadline>statement_timestamp()
			AND due.deadline<=statement_timestamp()+b.warning_before_seconds*interval '1 second'
			AND NOT EXISTS (SELECT 1 FROM sandbox_expiration_warnings w WHERE
				(w.tenant_id,w.sandbox_id,w.incarnation_id,w.deadline_at)=(b.tenant_id,b.id,b.incarnation_id,due.deadline))
		ORDER BY due.deadline,b.id LIMIT 24 FOR NO KEY UPDATE OF b SKIP LOCKED`, tenants, instances, owners)
	if err != nil {
		return err
	}
	due, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (warning, error) {
		var data warning
		err := row.Scan(&data.tenant, &data.project, &data.sandbox, &data.incarnation, &data.deadline, &data.reason)
		return data, err
	})
	if err != nil {
		return err
	}
	for _, item := range due {
		result, err := tx.Exec(ctx, `INSERT INTO sandbox_expiration_warnings(tenant_id,sandbox_id,incarnation_id,deadline_at)
			VALUES ($1,$2,$3,$4) ON CONFLICT DO NOTHING`, item.tenant, item.sandbox, item.incarnation, item.deadline)
		if err != nil {
			return err
		}
		if result.RowsAffected() == 0 {
			continue
		}
		if _, err := tx.Exec(ctx, `UPDATE runtime_sandboxes SET expiry_warning_deadline_at=$3,
			expiry_warned_at=clock_timestamp() WHERE tenant_id=$1 AND id=$2`,
			item.tenant, item.sandbox, item.deadline); err != nil {
			return err
		}
		if err := publish(ctx, tx, item.tenant, &item.project, nil, expiryWarningEvent, item.sandbox, item.reason); err != nil {
			return err
		}
	}
	return nil
}
