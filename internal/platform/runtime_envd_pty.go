package platform

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestpty"
	"runisle/internal/runtime"
)

// A helper hash alone is not proof of a supported version. Use a live,
// authorized Guest observation shared by the API and worker processes.
func (s *Service) envdTTYAvailable(actor Actor, binding RuntimeBinding) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var supported bool
	err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1`+sandboxJoin+` AND b.runtime_instance_id=$4 AND b.provider_identity=$5
        AND b.provider_kind='e2b_runtime' AND b.state='RUNNING' AND b.guest_agent_ready AND b.guest_pty_ready AND b.build_verified
        AND b.hard_expires_at>clock_timestamp() AND p.state='active' AND `+writeProjectPermission+`)`,
		actor.TenantID, actor.UserID, actor.Role, binding.InstanceID, binding.Provider.Fingerprint()).Scan(&supported)
	return err == nil && supported
}

func terminalAuthority(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord) (string, time.Time, error) {
	var expires time.Time
	var version int
	var owner bool
	if err := verifyPowerSession(ctx, tx, actor, b); err != nil {
		return "", expires, err
	}
	if err := tx.QueryRow(ctx, `SELECT k.expires_at,m.version,p.owner_id=$2 FROM api_keys k JOIN tenant_memberships m
        ON (m.tenant_id,m.user_id)=(k.tenant_id,k.user_id) JOIN projects p ON p.tenant_id=k.tenant_id
        WHERE k.tenant_id=$1 AND k.user_id=$2 AND k.id=$3 AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp()
        AND p.id=$4 AND p.state='active' AND m.revoked_at IS NULL`, actor.TenantID, actor.UserID, actor.KeyID, b.ProjectID).Scan(&expires, &version, &owner); err != nil {
		return "", expires, visibleError(err)
	}
	editor := ""
	if actor.Role != "admin" && !owner {
		if err := tx.QueryRow(ctx, `SELECT secret_grant_id::text FROM project_members WHERE tenant_id=$1 AND user_id=$2 AND project_id=$3 AND role='editor' FOR SHARE`,
			actor.TenantID, actor.UserID, b.ProjectID).Scan(&editor); err != nil {
			return "", expires, visibleError(err)
		}
	}
	grant, err := contentDigest([]any{actor.KeyID, version, owner, editor, b.SessionID, b.WorkspaceLeaseID, b.WorkspaceLeaseEpoch})
	return grant, expires, err
}

func checkEnvdAuthority(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord, p ptyRecord) error {
	grant, _, err := terminalAuthority(ctx, tx, actor, b)
	if err != nil {
		return err
	}
	if grant != p.EnvdAuthority {
		return NotFound()
	}
	return nil
}

func callEnvdPTY(ctx context.Context, tx pgx.Tx, e *runtime.E2B, actor Actor, b sandboxRecord, p ptyRecord, q guestpty.Request) (guestpty.State, error) {
	if !p.EnvdDispatched || !p.owns(b) {
		return guestpty.State{}, NotFound()
	}
	if q.Action != guestpty.Close {
		if !b.Readiness.PTYSupported {
			return guestpty.State{}, Unsupported("The Guest terminal capability is not verified.")
		}
		if err := checkEnvdAuthority(ctx, tx, actor, b, p); err != nil {
			return guestpty.State{}, err
		}
	}
	state, stream, err := e.EnvdTerminal(ctx, b.ref(), q, p.Envd)
	if err != nil {
		return guestpty.State{}, err
	}
	if q.Action == guestpty.Read || q.Action == guestpty.Open {
		if state.Cursor != p.Envd.Offset || p.Envd.Stream != stream {
			_, err = tx.Exec(ctx, `UPDATE runtime_ptys SET envd_output_cursor=$3,envd_stream=$4 WHERE tenant_id=$1 AND id=$2`,
				actor.TenantID, p.ID, state.Cursor, stream)
		}
	}
	return state, err
}

func unconfirmedInput() *Error {
	return conflicts("PTY_INPUT_PENDING", "Terminal input was dispatched without a confirmed receipt. Close this terminal before entering more input.")
}

// No envd input nonce exists. Persist the reservation in a committed
// transaction before making a non-repeatable SendInput request.
func reserveEnvdInput(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord, p ptyRecord, sequence int64) error {
	if err := checkEnvdAuthority(ctx, tx, actor, b, p); err != nil {
		return err
	}
	if p.EnvdPending {
		return unconfirmedInput()
	}
	if p.Envd.Next != sequence {
		return conflicts("PTY_INPUT_SEQUENCE", "The terminal input sequence has changed.")
	}
	_, err := tx.Exec(ctx, `UPDATE runtime_ptys SET envd_input_pending=true WHERE tenant_id=$1 AND id=$2`, actor.TenantID, p.ID)
	return err
}

func (s *Service) dispatchEnvdInput(ctx context.Context, cmd Command, sandbox, terminal string, version *int, q guestpty.Request) (TerminalView, error) {
	var observed guestpty.State
	err := s.withPTY(ctx, cmd.Actor, sandbox, terminal, func(tx pgx.Tx, actor Actor, b sandboxRecord, p ptyRecord) error {
		if !p.EnvdPending || p.Envd.Next != q.Sequence {
			return unconfirmedInput()
		}
		if err := checkPTYStatus(b, p, version); err != nil {
			return err
		}
		if err := s.canChangePTY(ctx, tx, actor, b); err != nil {
			return err
		}
		var err error
		observed, err = s.callPTY(ctx, tx, actor, b, p, q)
		if err != nil || observed.ID != p.ID || observed.NextInputSequence != q.Sequence+1 {
			if err != nil {
				if problem := runtimeProblem(err); problem.Status == 403 || problem.Status == 404 {
					return problem
				}
			}
			return unconfirmedInput()
		}
		if _, err := tx.Exec(ctx, `UPDATE runtime_ptys SET envd_input_pending=false,envd_next_input=$3 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, p.ID, observed.NextInputSequence); err != nil {
			return err
		}
		if len(q.Input) != 0 {
			if err := recordSandboxActivity(ctx, tx, actor.TenantID, b.ID, false); err != nil {
				return err
			}
		}
		cmd.Actor = actor
		return audit(ctx, tx, cmd, "sandbox.pty.write", p.ID, "accepted")
	})
	return terminalView(observed, err)
}
