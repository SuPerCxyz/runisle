package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestdebug"
	"runisle/internal/runtime"
)

const debugStopOperation = "sandbox.debug.stop"

type DebugSession struct {
	ID          string                `json:"debug_session_id"`
	SandboxID   string                `json:"sandbox_id"`
	WorkspaceID string                `json:"workspace_id"`
	State       string                `json:"state"`
	Adapter     string                `json:"adapter"`
	Event       string                `json:"last_event,omitempty"`
	Frames      []guestdebug.Frame    `json:"stack_frames,omitempty"`
	Variables   []guestdebug.Variable `json:"variables,omitempty"`
	Truncated   bool                  `json:"truncated,omitempty"`
}

type debugRecord struct {
	DebugSession
	Incarnation       string
	Generation        int64
	WorkspaceLease    string
	WorkspaceEpoch    int64
	Deadline          time.Time
	Stop              *string
	LaunchErrorCode   *string
	LaunchErrorStatus *int
}

func (d debugRecord) owns(b sandboxRecord) bool {
	return d.Incarnation == b.Readiness.IncarnationID && d.Generation == b.Ownership &&
		d.WorkspaceID == valueOrEmpty(b.WorkspaceID) && d.WorkspaceLease == valueOrEmpty(b.WorkspaceLeaseID) &&
		b.WorkspaceLeaseEpoch != nil && d.WorkspaceEpoch == *b.WorkspaceLeaseEpoch
}

func (d debugRecord) terminal() bool { return d.State == "stopped" || d.State == "failed" }

func (s *Service) HasGuestDebug(actor Actor) bool {
	return slices.ContainsFunc(s.tenantRuntimes(actor.TenantID), func(binding RuntimeBinding) bool {
		provider, ok := binding.Provider.(runtime.DebugProvider)
		return ok && len(provider.DebugAdapters()) > 0
	})
}

type StartDebug struct {
	guestdebug.Start
	WorkspaceID string `json:"workspace_id"`
	Version     *int   `json:"expected_version,omitempty"`
}

type ChangeDebug struct {
	Action      string                  `json:"action"`
	Breakpoints []guestdebug.Breakpoint `json:"breakpoints,omitempty"`
	Version     *int                    `json:"expected_version,omitempty"`
}

type debugStopRequest struct {
	SandboxID string `json:"sandbox_id"`
	SessionID string `json:"debug_session_id"`
}

func readDebug(ctx context.Context, tx pgx.Tx, actor Actor, id string, lock bool) (debugRecord, error) {
	var row debugRecord
	query := `SELECT id,sandbox_id,workspace_id,state,adapter,last_event,incarnation_id,ownership_generation,workspace_lease_id,
		workspace_lease_epoch,deadline_at,stop_operation_id,launch_error_code,launch_error_status FROM runtime_debug_sessions WHERE tenant_id=$1 AND id=$2 AND owner_id=$3`
	if lock {
		query += ` FOR UPDATE`
	}
	err := tx.QueryRow(ctx, query, actor.TenantID, id, actor.UserID).Scan(&row.ID, &row.SandboxID, &row.WorkspaceID, &row.State, &row.Adapter, &row.Event,
		&row.Incarnation, &row.Generation, &row.WorkspaceLease, &row.WorkspaceEpoch, &row.Deadline, &row.Stop, &row.LaunchErrorCode, &row.LaunchErrorStatus)
	return row, visibleError(err)
}

func authorizeDebug(ctx context.Context, tx pgx.Tx, actor Actor, id string) error {
	record, err := readDebug(ctx, tx, actor, id, false)
	if err != nil {
		return err
	}
	return authorizeSandboxWrite(ctx, tx, actor, record.SandboxID, nil)
}

func (s *Service) loadDebug(ctx context.Context, tx pgx.Tx, actor Actor, id string) (debugRecord, sandboxRecord, error) {
	row, err := readDebug(ctx, tx, actor, id, false)
	if err != nil {
		return row, sandboxRecord{}, err
	}
	box, err := readOwnSandbox(ctx, tx, actor, row.SandboxID, true)
	if err != nil {
		return row, box, err
	}
	row, err = readDebug(ctx, tx, actor, id, true)
	return row, box, err
}

func (s *Service) debugProvider(actor Actor, box sandboxRecord, adapter string) (runtime.DebugProvider, error) {
	provider, err := s.providerFor(actor, box)
	if err != nil {
		return nil, err
	}
	debugger, ok := provider.(runtime.DebugProvider)
	if !ok || !slices.Contains(debugger.DebugAdapters(), adapter) {
		return nil, Unsupported("This sandbox does not have the requested debug adapter.")
	}
	return debugger, nil
}

func checkDebugAccess(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord, workspace string) error {
	if err := b.canExecute(); err != nil {
		return err
	}
	if b.WorkspaceID == nil || *b.WorkspaceID != workspace || b.WorkspaceLeaseID == nil || b.WorkspaceLeaseEpoch == nil {
		return conflicts("WORKSPACE_NOT_READY", "A matching, authorized Guest Workspace is required for debugging.")
	}
	if err := taskWorkspaceWritable(ctx, tx, actor.TenantID, workspace); err != nil {
		return err
	}
	return b.verifyWorkspaceFence(ctx, tx, actor, true)
}

func (s *Service) StartDebugSession(ctx context.Context, cmd Command, sandbox string, input StartDebug) (DebugSession, error) {
	if !ValidID(sandbox) || !ValidID(input.WorkspaceID) || !input.Start.Valid() {
		return DebugSession{}, Invalid("A supported adapter, Workspace program, and bounded breakpoint list are required.")
	}
	id, err := mutate(ctx, s, cmd, "sandbox.debug.start", []any{sandbox, input},
		func(tx pgx.Tx, actor Actor) error { return authorizeSandboxWrite(ctx, tx, actor, sandbox, nil) },
		func(tx pgx.Tx, actor Actor) (string, error) {
			box, err := readOwnSandbox(ctx, tx, actor, sandbox, true)
			if err != nil {
				return "", err
			}
			if input.Version != nil && *input.Version != box.Version {
				return "", StaleVersion()
			}
			if err := runtimeBusy(ctx, tx, actor, box); err != nil {
				return "", err
			}
			if err := checkDebugAccess(ctx, tx, actor, box, input.WorkspaceID); err != nil {
				return "", err
			}
			if !slices.Contains(box.Readiness.DebugAdapters, input.Adapter) {
				return "", Unsupported("The Guest has not verified this debug adapter.")
			}
			if _, err := s.debugProvider(actor, box, input.Adapter); err != nil {
				return "", err
			}
			if _, err := tx.Exec(ctx, `UPDATE runtime_debug_sessions SET state='failed',last_event='expired'
				WHERE tenant_id=$1 AND sandbox_id=$2 AND state IN ('starting','running','paused') AND deadline_at<=clock_timestamp()`,
				actor.TenantID, sandbox); err != nil {
				return "", err
			}
			deadline := minDeadline(time.Now().Add(guestdebug.MaxSession), box.activityDeadline()).UTC().Truncate(time.Microsecond)
			id := NewID("debug")
			tag, err := tx.Exec(ctx, `INSERT INTO runtime_debug_sessions(tenant_id,id,sandbox_id,workspace_id,owner_id,incarnation_id,
				ownership_generation,workspace_lease_id,workspace_lease_epoch,adapter,deadline_at)
				VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11) ON CONFLICT DO NOTHING`,
				actor.TenantID, id, box.ID, input.WorkspaceID, actor.UserID, box.Readiness.IncarnationID, box.Ownership,
				box.WorkspaceLeaseID, box.WorkspaceLeaseEpoch, input.Adapter, deadline)
			if err != nil {
				return "", err
			}
			if tag.RowsAffected() != 1 {
				return "", conflicts("DEBUG_SESSION_ACTIVE", "This Guest already has an active debug session.")
			}
			return id, audit(ctx, tx, Command{Actor: actor, RequestID: cmd.RequestID}, "sandbox.debug.reserve", id, "starting")
		})
	if err != nil {
		return DebugSession{}, err
	}
	var view DebugSession
	var problem error
	err = s.transaction(ctx, func(tx pgx.Tx) error {
		actor, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		if err := authorizeDebug(ctx, tx, actor, id); err != nil {
			return err
		}
		d, b, err := s.loadDebug(ctx, tx, actor, id)
		if err != nil {
			return err
		}
		if d.LaunchErrorCode != nil && d.LaunchErrorStatus != nil {
			return &Error{Code: *d.LaunchErrorCode, Status: *d.LaunchErrorStatus, Message: "The Guest rejected this debug launch."}
		}
		if d.State != "starting" || d.Stop != nil {
			view = d.DebugSession
			return nil
		}
		if !d.owns(b) || !time.Now().Before(d.Deadline) {
			return conflicts("EXPIRED", "The reserved debug session lost its Guest or expired.")
		}
		if err := checkDebugAccess(ctx, tx, actor, b, input.WorkspaceID); err != nil {
			return err
		}
		provider, err := s.debugProvider(actor, b, d.Adapter)
		if err != nil {
			return err
		}
		launch, cancel := context.WithDeadline(ctx, minDeadline(d.Deadline, b.activityDeadline()))
		defer cancel()
		result, err := provider.GuestDebug(launch, b.ref(), guestdebug.Request{ID: d.ID, Action: "start", Start: &input.Start, Deadline: d.Deadline})
		if err != nil {
			rejection := runtimeProblem(err)
			problem = rejection
			if rejection.Retryable {
				return nil
			}
			_, err = tx.Exec(ctx, `UPDATE runtime_debug_sessions SET state='failed',last_event='launch_failed',
				launch_error_code=$3,launch_error_status=$4 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, d.ID, rejection.Code, rejection.Status)
			return err
		}
		view, err = saveDebugView(ctx, tx, actor, d, result)
		if err != nil {
			return err
		}
		if err := recordSandboxActivity(ctx, tx, actor.TenantID, b.ID, false); err != nil {
			return err
		}
		return record(ctx, tx, Command{Actor: actor, RequestID: cmd.RequestID}, &b.ProjectID, nil, "sandbox.debug.start", d.ID, view.State)
	})
	if err == nil {
		err = problem
	}
	return view, err
}

func (s *Service) GetDebugSession(ctx context.Context, caller Actor, id string, includeVars bool, frame *int) (DebugSession, error) {
	if !ValidID(id) || frame != nil && (*frame < 0 || *frame > 2147483647) {
		return DebugSession{}, Invalid("Invalid debug session or stack frame.")
	}
	var view DebugSession
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		actor, err := currentActor(ctx, tx, caller)
		if err != nil {
			return err
		}
		if err := authorizeDebug(ctx, tx, actor, id); err != nil {
			return err
		}
		d, b, err := s.loadDebug(ctx, tx, actor, id)
		if err != nil {
			return err
		}
		view = d.DebugSession
		if d.terminal() || d.Stop != nil {
			return nil
		}
		if d.Incarnation != b.Readiness.IncarnationID || d.Generation != b.Ownership || sandboxStoppedForPTY(b) {
			view, err = saveDebugView(ctx, tx, actor, d, guestdebug.View{State: "stopped", Event: "guest_released"})
			return err
		}
		if !d.owns(b) {
			return conflicts("WORKSPACE_NOT_READY", "The active Guest no longer has this debug session's Workspace lease.")
		}
		if !time.Now().Before(d.Deadline) {
			// The session is no longer usable. Only the stop worker can attest
			// to cleanup when the Guest has not yet acknowledged it.
			view, err = saveDebugView(ctx, tx, actor, d, guestdebug.View{State: "failed", Event: "expired"})
			return err
		}
		if b.State != "RUNNING" {
			view.Event = "guest_unavailable"
			return nil
		}
		if err := checkDebugAccess(ctx, tx, actor, b, d.WorkspaceID); err != nil {
			return err
		}
		debugger, err := s.debugProvider(actor, b, d.Adapter)
		if err != nil {
			return err
		}
		query, cancel := context.WithDeadline(ctx, minDeadline(d.Deadline, b.activityDeadline()))
		defer cancel()
		result, err := debugger.GuestDebug(query, b.ref(), guestdebug.Request{ID: d.ID, Action: "get", IncludeVars: includeVars, FrameID: frame})
		if err != nil {
			var issue *runtime.Error
			if d.State == "starting" && errors.As(err, &issue) && issue.Code == "DEBUG_SESSION_MISSING" {
				return nil
			}
			return runtimeProblem(err)
		}
		view, err = saveDebugView(ctx, tx, actor, d, result)
		return err
	})
	return view, err
}

func saveDebugView(ctx context.Context, tx pgx.Tx, actor Actor, prior debugRecord, view guestdebug.View) (DebugSession, error) {
	result := prior.DebugSession
	switch view.State {
	case "starting", "running", "paused", "stopped", "failed":
		result.State, result.Event = view.State, view.Event
	default:
		return DebugSession{}, conflicts("DEBUG_SESSION_UNVERIFIED", "The Guest returned an invalid debug state.")
	}
	if len(view.Event) > 128 || len(view.Frames) > guestdebug.MaxFrames || len(view.Variables) > guestdebug.MaxVariables {
		return DebugSession{}, conflicts("DEBUG_SESSION_UNVERIFIED", "The Guest exceeded the debug response limits.")
	}
	if prior.State != view.State || prior.Event != view.Event {
		if _, err := tx.Exec(ctx, `UPDATE runtime_debug_sessions SET state=$3,last_event=$4 WHERE tenant_id=$1 AND id=$2`,
			actor.TenantID, prior.ID, view.State, view.Event); err != nil {
			return DebugSession{}, err
		}
	}
	result.Frames, result.Variables, result.Truncated = view.Frames, view.Variables, view.Truncated
	return result, nil
}

func (s *Service) ChangeDebugSession(ctx context.Context, cmd Command, id string, input ChangeDebug) (DebugSession, error) {
	if !ValidID(id) || !guestdebug.ValidAction(input.Action, input.Breakpoints) {
		return DebugSession{}, Invalid("This debug action or breakpoint list is unavailable.")
	}
	return mutate(ctx, s, cmd, "sandbox.debug.action", []any{id, input},
		func(tx pgx.Tx, actor Actor) error { return authorizeDebug(ctx, tx, actor, id) },
		func(tx pgx.Tx, actor Actor) (DebugSession, error) {
			d, b, err := s.loadDebug(ctx, tx, actor, id)
			if err != nil {
				return DebugSession{}, err
			}
			if input.Version != nil && *input.Version != b.Version {
				return DebugSession{}, StaleVersion()
			}
			if d.terminal() || d.Stop != nil || !d.owns(b) || !time.Now().Before(d.Deadline) {
				return DebugSession{}, conflicts("INVALID_STATE", "This debug session no longer owns an active Guest.")
			}
			if err := checkDebugAccess(ctx, tx, actor, b, d.WorkspaceID); err != nil {
				return DebugSession{}, err
			}
			debugger, err := s.debugProvider(actor, b, d.Adapter)
			if err != nil {
				return DebugSession{}, err
			}
			hash := sha256.Sum256([]byte(cmd.Key))
			query, cancel := context.WithDeadline(ctx, minDeadline(d.Deadline, b.activityDeadline()))
			defer cancel()
			result, err := debugger.GuestDebug(query, b.ref(), guestdebug.Request{ID: d.ID, Action: input.Action, Nonce: hex.EncodeToString(hash[:]), Breakpoints: input.Breakpoints})
			if err != nil {
				return DebugSession{}, runtimeProblem(err)
			}
			result.Variables, result.Frames = nil, nil
			updated, err := saveDebugView(ctx, tx, actor, d, result)
			if err != nil {
				return DebugSession{}, err
			}
			if err := recordSandboxActivity(ctx, tx, actor.TenantID, b.ID, false); err != nil {
				return DebugSession{}, err
			}
			return updated, audit(ctx, tx, Command{Actor: actor, RequestID: cmd.RequestID}, "sandbox.debug."+input.Action, d.ID, updated.State)
		})
}

func (s *Service) StopDebugSession(ctx context.Context, cmd Command, id string, version *int) (Operation, error) {
	if !ValidID(id) {
		return Operation{}, Invalid("Invalid debug session ID.")
	}
	return mutate(ctx, s, cmd, debugStopOperation, []any{id, version},
		func(tx pgx.Tx, actor Actor) error { return authorizeDebug(ctx, tx, actor, id) },
		func(tx pgx.Tx, actor Actor) (Operation, error) {
			d, b, err := s.loadDebug(ctx, tx, actor, id)
			if err != nil {
				return Operation{}, err
			}
			if version != nil && *version != b.Version {
				return Operation{}, StaleVersion()
			}
			if d.Stop != nil {
				return scanOperation(tx.QueryRow(ctx, `SELECT `+operationFields+` FROM operations o WHERE tenant_id=$1 AND id=$2`, actor.TenantID, *d.Stop))
			}
			op, err := enqueueRuntime(ctx, tx, actor, cmd, NewID("op"), b.ProjectID, d.ID, debugStopOperation, debugStopRequest{SandboxID: b.ID, SessionID: d.ID})
			if err != nil {
				return Operation{}, err
			}
			_, err = tx.Exec(ctx, `UPDATE runtime_debug_sessions SET stop_operation_id=$3 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, d.ID, op.ID)
			return op, err
		})
}

func (s *Service) processDebugStop(ctx context.Context, job *claim) error {
	var request debugStopRequest
	if err := json.Unmarshal(job.Payload, &request); err != nil || !ValidID(request.SessionID) || !ValidID(request.SandboxID) {
		return Invalid("Invalid persisted debug cleanup request.")
	}
	ctx, cancel := context.WithTimeout(ctx, operationLease/2)
	defer cancel()
	return s.transaction(ctx, func(tx pgx.Tx) error {
		if _, err := lockOperationLease(ctx, tx, job); err != nil {
			return err
		}
		owner := job.Command.Actor
		b, err := readSandbox(ctx, tx, Actor{TenantID: owner.TenantID, UserID: owner.UserID, Role: "admin"}, request.SandboxID, true)
		if err != nil {
			return err
		}
		d, err := readDebug(ctx, tx, owner, request.SessionID, true)
		if err != nil {
			return err
		}
		if d.SandboxID != b.ID || d.Stop == nil || *d.Stop != job.ID {
			return conflicts("STALE_OPERATION", "The operation does not own this debug session.")
		}
		if d.Incarnation == b.Readiness.IncarnationID && d.Generation == b.Ownership && !sandboxStoppedForPTY(b) {
			debugger, err := s.debugProvider(owner, b, d.Adapter)
			var view guestdebug.View
			if err == nil {
				view, err = debugger.GuestDebug(ctx, b.ref(), guestdebug.Request{ID: d.ID, Action: "stop"})
			}
			var missing *runtime.Error
			absent := errors.As(err, &missing) && missing.Code == "DEBUG_SESSION_MISSING"
			if !absent && (err != nil || view.State != "stopped") {
				problem := &Error{Code: "DEBUG_STOP_PENDING", Message: "The Guest has not confirmed debugger and process cleanup.", Status: 503, Retryable: true}
				if job.Attempts < job.MaxAttempts {
					return finishOperation(ctx, tx, job, "pending", problem, time.Second<<min(job.Attempts-1, 6))
				}
				return finishOperation(ctx, tx, job, "failed", problem, 0)
			}
		}
		if _, err := saveDebugView(ctx, tx, owner, d, guestdebug.View{State: "stopped", Event: "released"}); err != nil {
			return err
		}
		return finishOperation(ctx, tx, job, "succeeded", nil, 0)
	})
}
