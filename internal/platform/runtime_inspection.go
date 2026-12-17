package platform

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/nativeguest"
	"runisle/internal/runtime"
)

type ProcessPage struct {
	Items []nativeguest.Process `json:"items"`
	Next  *string               `json:"next_cursor"`
}

type SandboxMetric struct {
	Source string `json:"source"`
	Stale  bool   `json:"stale"`
	nativeguest.Metrics
}

type MetricPage struct {
	Items []SandboxMetric `json:"items"`
	Next  *string         `json:"next_cursor"`
}

type SignalInput struct {
	ExecutionID string `json:"execution_id,omitempty"`
	PID         int    `json:"pid"`
	Signal      string `json:"signal"`
	Version     *int   `json:"expected_version,omitempty"`
}

func (s *Service) HasGuestInspection(actor Actor) bool {
	return slices.ContainsFunc(s.tenantRuntimes(actor.TenantID), func(b RuntimeBinding) bool {
		_, ok := b.Provider.(runtime.GuestInspector)
		return ok && b.Provider.Kind() == runtime.NativeKind
	})
}

func (s *Service) inspectGuest(ctx context.Context, actor Actor, b sandboxRecord, action string) (nativeguest.Inspection, error) {
	var empty nativeguest.Inspection
	if b.ParentTestOperation != nil {
		return empty, conflicts("TEST_RUN_MANAGED", "Use the owning TestRun for diagnostics.")
	}
	if err := b.canExecute(); err != nil {
		return empty, err
	}
	provider, err := s.providerFor(actor, b)
	if err != nil {
		return empty, err
	}
	inspector, ok := provider.(runtime.GuestInspector)
	if !ok || provider.Kind() != runtime.NativeKind {
		return empty, Unsupported("This runtime cannot inspect live Guest processes and metrics.")
	}
	read, cancel := context.WithDeadline(ctx, minDeadline(b.activityDeadline(), time.Now().Add(4*time.Second)))
	defer cancel()
	data, err := inspector.InspectGuest(read, b.ref(), action)
	if err != nil {
		return empty, runtimeProblem(err)
	}
	return data, nil
}

func (s *Service) SandboxMetrics(ctx context.Context, actor Actor, id, since, until string, step int) (MetricPage, error) {
	var page MetricPage
	b, err := readOwnSandbox(ctx, s.pool, actor, id, false)
	if err != nil {
		return page, err
	}
	if since != "" || until != "" || step != 0 {
		return page, Unsupported("This runtime supports a live Guest sample only. Historical queries are unavailable.")
	}
	report, err := s.inspectGuest(ctx, actor, b, "metrics")
	if err != nil {
		return page, err
	}
	if report.Metrics == nil {
		return page, conflicts("GUEST_METRICS_UNAVAILABLE", "A Guest sample could not be verified.")
	}
	age := time.Since(report.Metrics.ObservedAt)
	page.Items = []SandboxMetric{{Source: "guest", Stale: age > 30*time.Second || age < -30*time.Second, Metrics: *report.Metrics}}
	return page, nil
}

func (s *Service) SandboxProcesses(ctx context.Context, actor Actor, id, cursor string, limit int) (ProcessPage, error) {
	var page ProcessPage
	if limit < 1 || limit > 200 {
		return page, Invalid("Invalid process limit.")
	}
	b, err := readOwnSandbox(ctx, s.pool, actor, id, false)
	if err != nil {
		return page, err
	}
	report, err := s.inspectGuest(ctx, actor, b, "processes")
	if err != nil {
		return page, err
	}
	// Hide execution identifiers outside the actor's operation visibility.
	var execution string
	if err := s.pool.QueryRow(ctx, `SELECT COALESCE((SELECT e.id FROM runtime_executions e
 JOIN operations o ON (o.tenant_id,o.id)=(e.tenant_id,e.operation_id)
 WHERE e.tenant_id=$1 AND e.sandbox_id=$4 AND e.operation_id=$5 AND e.incarnation_id=$6 AND `+readOperationPermission+`),'')`,
		actor.TenantID, actor.UserID, actor.Role, b.ID, b.ActiveOperation, b.Readiness.IncarnationID).Scan(&execution); err != nil {
		return page, err
	}
	keys := []string{actor.TenantID, actor.UserID, b.ID, b.Readiness.IncarnationID, b.ActiveOperation}
	for i, p := range report.Processes {
		keys = append(keys, strconv.Itoa(p.PID))
		if p.ExecutionID != execution {
			report.Processes[i].ExecutionID = ""
		}
	}
	prefix := "processes." + directoryHash(keys...) + "."
	start := 0
	if cursor != "" {
		raw, ok := strings.CutPrefix(cursor, prefix)
		if !ok {
			return page, conflicts("STALE_CURSOR", "The Guest process set changed. Refresh the first page.")
		}
		start, err = strconv.Atoi(raw)
		if err != nil || start < 1 || start >= len(report.Processes) || raw != strconv.Itoa(start) {
			return page, Invalid("Invalid process cursor.")
		}
	}
	end := min(start+limit, len(report.Processes))
	page.Items = report.Processes[start:end]
	if end < len(report.Processes) {
		next := prefix + strconv.Itoa(end)
		page.Next = &next
	}
	return page, nil
}

// A PID is never sent to a Host or used directly as a signal destination.
// Cancel the existing execution only when this Guest still reports that exact
// PID as a member of its execution cgroup. The worker settles and reaps it.
func (s *Service) KillSandboxProcess(ctx context.Context, cmd Command, id string, input SignalInput) (Operation, error) {
	if input.PID <= 1 || input.PID > 2147483647 || !ValidID(input.ExecutionID) {
		return Operation{}, Invalid("Select a running execution ID and its Guest PID.")
	}
	if input.Signal != "KILL" {
		return Operation{}, Unsupported("Only KILL is available for an execution's entire Guest cgroup.")
	}
	return mutate(ctx, s, cmd, "sandbox.process.kill", []any{id, input},
		func(tx pgx.Tx, actor Actor) error {
			if err := requireAdmin(tx, actor); err != nil {
				return err
			}
			return authorizeSandboxWrite(ctx, tx, actor, id, nil)
		},
		func(tx pgx.Tx, actor Actor) (Operation, error) {
			var operation, incarnation string
			if err := tx.QueryRow(ctx, `SELECT o.id,e.incarnation_id FROM operations o
 JOIN runtime_executions e ON (e.tenant_id,e.operation_id)=(o.tenant_id,o.id)
 WHERE o.tenant_id=$1 AND e.sandbox_id=$2 AND e.id=$3 AND o.kind='sandbox.exec'
 AND e.state='running' AND o.status='running' AND e.dispatched AND o.parent_test_operation_id IS NULL
 FOR UPDATE OF o`, actor.TenantID, id, input.ExecutionID).Scan(&operation, &incarnation); err != nil {
				return Operation{}, visibleError(err)
			}
			b, err := readOwnSandbox(ctx, tx, actor, id, true)
			if err != nil {
				return Operation{}, err
			}
			if input.Version != nil && *input.Version != b.Version {
				return Operation{}, StaleVersion()
			}
			if b.ActiveOperation != operation || incarnation != b.Readiness.IncarnationID {
				return Operation{}, conflicts("STALE_OPERATION", "This execution no longer owns the Guest.")
			}
			report, err := s.inspectGuest(ctx, actor, b, "processes")
			if err != nil {
				return Operation{}, err
			}
			if !slices.ContainsFunc(report.Processes, func(p nativeguest.Process) bool {
				return p.PID == input.PID && p.ExecutionID == input.ExecutionID && p.State != "exited"
			}) {
				return Operation{}, NotFound()
			}
			op, err := scanOperation(tx.QueryRow(ctx, `UPDATE operations o SET status='cancel_requested',version=version+1
 WHERE tenant_id=$1 AND id=$2 AND status='running' RETURNING `+operationFields, actor.TenantID, operation))
			if err != nil {
				return Operation{}, err
			}
			return op, record(ctx, tx, cmd, &b.ProjectID, &op.ID, "sandbox.process.kill", b.ID, op.State)
		})
}
