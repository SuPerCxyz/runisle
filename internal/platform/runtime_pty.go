package platform

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestpty"
	"runisle/internal/runtime"
)

type OpenPTY struct {
	Executable string   `json:"executable"`
	Args       []string `json:"args"`
	WorkingDir string   `json:"working_dir"`
	Rows       int      `json:"rows"`
	Cols       int      `json:"cols"`
	Version    *int     `json:"expected_version,omitempty"`
}

type TerminalView struct {
	ID                string `json:"pty_id"`
	State             string `json:"state"`
	Rows              int    `json:"rows"`
	Cols              int    `json:"cols"`
	Output            string `json:"output"`
	Cursor            string `json:"output_cursor"`
	Truncated         bool   `json:"truncated"`
	NextInputSequence int64  `json:"next_input_sequence"`
	EOF               bool   `json:"eof"`
}

type ptyRecord struct {
	ID               string
	Incarnation      string
	Ownership        int64
	Deadline         time.Time
	Rows             int
	Cols             int
	Opened           bool
	CloseOperation   *string
	ClosedAt         *time.Time
	EnvdDispatched   bool
	EnvdPending      bool
	EnvdAuthority    string
	ResizeGeneration int64
	Envd             runtime.EnvdPTYCursor
}

func (t ptyRecord) owns(b sandboxRecord) bool {
	return t.Incarnation == b.Readiness.IncarnationID && t.Ownership == b.Ownership
}

func (t ptyRecord) unavailable(cursor int64, state string) guestpty.State {
	return guestpty.State{ID: t.ID, Rows: t.Rows, Cols: t.Cols, State: state, Cursor: cursor, NextInputSequence: t.Envd.Next, EOF: true, Truncated: t.Opened}
}

func parsePTYCursor(value string) (int64, error) {
	if value == "" {
		return 0, nil
	}
	cursor, err := strconv.ParseInt(value, 10, 64)
	if err != nil || cursor < 0 || strconv.FormatInt(cursor, 10) != value {
		return 0, Invalid("Invalid terminal output cursor.")
	}
	return cursor, nil
}

func terminalView(state guestpty.State, err error) (TerminalView, error) {
	if err != nil {
		return TerminalView{}, err
	}
	return TerminalView{ID: state.ID, State: state.State, Rows: state.Rows, Cols: state.Cols,
		Output: base64.StdEncoding.EncodeToString(state.Output), Cursor: strconv.FormatInt(state.Cursor, 10),
		Truncated: state.Truncated, NextInputSequence: state.NextInputSequence, EOF: state.EOF}, nil
}

func readPTYRecord(ctx context.Context, tx pgx.Tx, actor Actor, sandbox, terminal string) (ptyRecord, error) {
	if !ValidID(terminal) {
		return ptyRecord{}, Invalid("Invalid terminal ID.")
	}
	var p ptyRecord
	err := tx.QueryRow(ctx, `SELECT id,incarnation_id,ownership_generation,deadline_at,rows,cols,opened,close_operation_id,closed_at,
			envd_open_dispatched,envd_input_pending,envd_authority,resize_generation,envd_next_input,envd_output_cursor,envd_stream
		FROM runtime_ptys WHERE tenant_id=$1 AND sandbox_id=$2 AND id=$3 AND owner_id=$4 FOR UPDATE`,
		actor.TenantID, sandbox, terminal, actor.UserID).
		Scan(&p.ID, &p.Incarnation, &p.Ownership, &p.Deadline, &p.Rows, &p.Cols, &p.Opened, &p.CloseOperation, &p.ClosedAt,
			&p.EnvdDispatched, &p.EnvdPending, &p.EnvdAuthority, &p.ResizeGeneration, &p.Envd.Next, &p.Envd.Offset, &p.Envd.Stream)
	p.Envd.Rows, p.Envd.Cols = p.Rows, p.Cols
	return p, visibleError(err)
}

func (s *Service) HasPTYRuntime(actor Actor) bool {
	for _, binding := range s.tenantRuntimes(actor.TenantID) {
		if _, ok := binding.Provider.(runtime.PTYProvider); ok {
			return true
		}
		if e, ok := binding.Provider.(*runtime.E2B); ok && e.AllowsGuestWorkspace() && s.envdTTYAvailable(actor, binding) {
			return true
		}
	}
	return false
}

func (s *Service) ptyProvider(actor Actor, sandbox sandboxRecord) (runtime.Provider, error) {
	provider, err := s.providerFor(actor, sandbox)
	if err != nil {
		return nil, err
	}
	if e, ok := provider.(*runtime.E2B); ok && e.AllowsGuestWorkspace() {
		return provider, nil
	}
	if _, ok := provider.(runtime.PTYProvider); !ok {
		return nil, Unsupported("This runtime does not provide a Guest terminal.")
	}
	return provider, nil
}

func (s *Service) canChangePTY(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord) error {
	if err := runtimeBusy(ctx, tx, actor, b); err != nil {
		return err
	}
	if err := b.canExecute(); err != nil {
		return err
	}
	if !b.Readiness.PTYSupported {
		return Unsupported("Guest terminal support has not been verified for this instance.")
	}
	if b.WorkspaceID == nil {
		return nil
	}
	if err := taskWorkspaceWritable(ctx, tx, actor.TenantID, *b.WorkspaceID); err != nil {
		return err
	}
	return b.verifyWorkspaceFence(ctx, tx, actor, true)
}

func (s *Service) OpenSandboxPTY(ctx context.Context, cmd Command, id string, input OpenPTY) (TerminalView, error) {
	if input.WorkingDir == "." {
		input.WorkingDir = "/workspace"
	} else if fs.ValidPath(input.WorkingDir) {
		input.WorkingDir = "/workspace/" + input.WorkingDir
	}
	if !validGuestCwd(input.WorkingDir) || !path.IsAbs(input.Executable) || path.Clean(input.Executable) != input.Executable ||
		input.Executable == "/" || !guestpty.ValidSize(input.Rows, input.Cols) || len(input.Args) > 64 {
		return TerminalView{}, Invalid("A Guest executable, workspace directory and valid terminal size are required.")
	}
	for _, argument := range append(append([]string(nil), input.Args...), input.Executable, input.WorkingDir) {
		if len(argument) > 4096 || strings.ContainsRune(argument, 0) {
			return TerminalView{}, Invalid("Invalid terminal command or arguments.")
		}
	}
	// Commit the identity and deadline before dispatch. A request that loses
	// its receipt can reach the same Guest terminal after an API restart.
	firstDispatch := false
	terminal, err := mutate(ctx, s, cmd, "sandbox.pty.open", []any{id, input},
		func(tx pgx.Tx, actor Actor) error { return authorizeSandboxWrite(ctx, tx, actor, id, nil) },
		func(tx pgx.Tx, actor Actor) (string, error) {
			b, err := readOwnSandbox(ctx, tx, actor, id, true)
			if err != nil {
				return "", err
			}
			if input.Version != nil && *input.Version != b.Version {
				return "", StaleVersion()
			}
			if _, err := s.ptyProvider(actor, b); err != nil {
				return "", err
			}
			if err := s.canChangePTY(ctx, tx, actor, b); err != nil {
				return "", err
			}
			deadline := b.activityDeadline()
			terminal := NewID("pty")
			authority := ""
			if b.ProviderKind == runtime.E2BKind {
				firstDispatch = true
				var expires time.Time
				authority, expires, err = terminalAuthority(ctx, tx, actor, b)
				if err != nil {
					return "", err
				}
				deadline = minDeadline(minDeadline(deadline, expires), time.Now().Add(24*time.Hour))
			}
			_, err = tx.Exec(ctx, `INSERT INTO runtime_ptys(tenant_id,id,sandbox_id,owner_id,incarnation_id,ownership_generation,deadline_at,rows,cols,envd_open_dispatched,envd_authority)
				VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, actor.TenantID, terminal, b.ID, actor.UserID, b.Readiness.IncarnationID,
				b.Ownership, deadline, input.Rows, input.Cols, firstDispatch, authority)
			return terminal, err
		})
	if err != nil {
		return TerminalView{}, err
	}
	var state guestpty.State
	err = s.withPTY(ctx, cmd.Actor, id, terminal, func(tx pgx.Tx, actor Actor, b sandboxRecord, p ptyRecord) error {
		if p.Opened || p.CloseOperation != nil {
			state, err = s.readPTYOutput(ctx, tx, actor, b, p, 0)
			return err
		}
		if !p.owns(b) {
			return conflicts("PTY_INCARNATION_CHANGED", "The Sandbox incarnation changed before the terminal was opened.")
		}
		if input.Version != nil && *input.Version != b.Version {
			return StaleVersion()
		}
		if err := s.canChangePTY(ctx, tx, actor, b); err != nil {
			return err
		}
		command := GuestAction{Executable: input.Executable, Args: input.Args, WorkingDir: input.WorkingDir}
		if b.PlanID != nil {
			plan, err := readEnvironmentPlan(ctx, tx, actor, *b.PlanID)
			if err != nil {
				return err
			}
			if _, err := s.validateExecutablePlan(ctx, tx, actor, plan, false); err != nil {
				return err
			}
			command, err = activateEnvironmentTool(command, plan)
			if err != nil {
				return err
			}
		}
		if err := applyPersonalEnvironment(ctx, tx, actor, b, &command); err != nil {
			return err
		}
		action := guestpty.Open
		if p.EnvdDispatched && !firstDispatch {
			action = guestpty.Read
		}
		state, err = s.callPTY(ctx, tx, actor, b, p, guestpty.Request{Action: action, Rows: input.Rows, Cols: input.Cols,
			Executable: command.Executable, Args: command.Args, Directory: command.WorkingDir, Env: command.Environment})
		if err != nil {
			return runtimeProblem(err)
		}
		if _, err := tx.Exec(ctx, `UPDATE runtime_ptys SET opened=true WHERE tenant_id=$1 AND id=$2`, actor.TenantID, p.ID); err != nil {
			return err
		}
		cmd.Actor = actor
		return audit(ctx, tx, cmd, "sandbox.pty.open", p.ID, state.State)
	})
	return terminalView(state, err)
}

func (s *Service) withPTY(ctx context.Context, caller Actor, sandbox, terminal string,
	use func(pgx.Tx, Actor, sandboxRecord, ptyRecord) error) error {
	return s.transaction(ctx, func(tx pgx.Tx) error {
		actor, err := currentActor(ctx, tx, caller)
		if err != nil {
			return err
		}
		if err := authorizeSandboxWrite(ctx, tx, actor, sandbox, nil); err != nil {
			return err
		}
		b, err := readOwnSandbox(ctx, tx, actor, sandbox, true)
		if err != nil {
			return err
		}
		p, err := readPTYRecord(ctx, tx, actor, sandbox, terminal)
		if err != nil {
			return err
		}
		return use(tx, actor, b, p)
	})
}

func (s *Service) callPTY(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord, p ptyRecord, request guestpty.Request) (guestpty.State, error) {
	provider, err := s.ptyProvider(actor, b)
	if err != nil {
		return guestpty.State{}, err
	}
	deadline := time.Now().Add(4 * time.Second)
	if request.Action != guestpty.Close {
		deadline = minDeadline(deadline, b.activityDeadline())
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	request.ID, request.Incarnation, request.Deadline = p.ID, p.Incarnation, p.Deadline.UTC()
	if e, ok := provider.(*runtime.E2B); ok {
		return callEnvdPTY(ctx, tx, e, actor, b, p, request)
	}
	return provider.(runtime.PTYProvider).GuestPTY(ctx, b.ref(), request)
}

func (s *Service) ReadSandboxPTY(ctx context.Context, actor Actor, sandbox, terminal, cursor string) (TerminalView, error) {
	offset, err := parsePTYCursor(cursor)
	if err != nil {
		return TerminalView{}, err
	}
	var state guestpty.State
	err = s.withPTY(ctx, actor, sandbox, terminal, func(tx pgx.Tx, actor Actor, b sandboxRecord, p ptyRecord) error {
		state, err = s.readPTYOutput(ctx, tx, actor, b, p, offset)
		return err
	})
	return terminalView(state, err)
}

func (s *Service) readPTYOutput(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord, p ptyRecord, cursor int64) (guestpty.State, error) {
	if p.EnvdDispatched && p.ClosedAt != nil {
		return p.unavailable(cursor, guestpty.Closed), nil
	}
	if !p.owns(b) || sandboxStoppedForPTY(b) {
		state := guestpty.Lost
		if p.ClosedAt != nil {
			state = guestpty.Closed
		}
		return p.unavailable(cursor, state), nil
	}
	if !time.Now().Before(p.Deadline) || !time.Now().Before(b.accessDeadline()) {
		return p.unavailable(cursor, guestpty.Expired), nil
	}
	if b.State != "RUNNING" {
		return guestpty.State{}, conflicts("GUEST_NOT_READY", "The Guest terminal cannot currently be read.")
	}
	if b.WorkspaceID != nil {
		if err := b.verifyWorkspaceFence(ctx, tx, actor, true); err != nil {
			return guestpty.State{}, err
		}
	}
	state, err := s.callPTY(ctx, tx, actor, b, p, guestpty.Request{Action: guestpty.Read, Cursor: cursor})
	var problem *runtime.Error
	if errors.As(err, &problem) && problem.Code == "PTY_SESSION_MISSING" {
		fallback := guestpty.Lost
		if p.ClosedAt != nil {
			fallback = guestpty.Closed
		}
		return p.unavailable(cursor, fallback), nil
	}
	if err != nil {
		return guestpty.State{}, runtimeProblem(err)
	}
	return state, nil
}

func (s *Service) WriteSandboxPTY(ctx context.Context, cmd Command, sandbox, terminal string, sequence int64, input []byte, version *int) (TerminalView, error) {
	if sequence < 0 || sequence >= guestpty.MaxSequence || len(input) > guestpty.MaxInput {
		return TerminalView{}, Invalid("Invalid terminal input size or sequence.")
	}
	nonce := sha256.Sum256([]byte(cmd.Key))
	request := guestpty.Request{Action: guestpty.Write, Input: input, Sequence: sequence, Nonce: hex.EncodeToString(nonce[:])}
	var observed guestpty.State
	reserved := false
	// The idempotency ledger records only acknowledgement and a request
	// digest. stdin and the Guest transcript are never written to SQL.
	_, err := mutate(ctx, s, cmd, "sandbox.pty.write", []any{sandbox, terminal, sequence, input, version},
		func(tx pgx.Tx, actor Actor) error { return authorizeSandboxWrite(ctx, tx, actor, sandbox, nil) },
		func(tx pgx.Tx, actor Actor) (bool, error) {
			b, p, err := s.checkPTYMutation(ctx, tx, actor, sandbox, terminal, version)
			if err != nil {
				return false, err
			}
			if p.EnvdDispatched {
				if err := reserveEnvdInput(ctx, tx, actor, b, p, sequence); err != nil {
					return false, err
				}
				reserved = true
				return true, nil
			}
			observed, err = s.callPTY(ctx, tx, actor, b, p, request)
			if err != nil {
				return false, runtimeProblem(err)
			}
			if observed.ID != p.ID || observed.NextInputSequence <= sequence {
				return false, ptyInputUnverified()
			}
			if len(input) != 0 {
				if err := recordSandboxActivity(ctx, tx, actor.TenantID, b.ID, false); err != nil {
					return false, err
				}
			}
			cmd.Actor = actor
			return true, audit(ctx, tx, cmd, "sandbox.pty.write", p.ID, "accepted")
		})
	if err != nil {
		return TerminalView{}, err
	}
	if observed.ID != "" {
		return terminalView(observed, nil)
	}
	if reserved {
		return s.dispatchEnvdInput(ctx, cmd, sandbox, terminal, version, request)
	}
	var replay guestpty.State
	err = s.withPTY(ctx, cmd.Actor, sandbox, terminal, func(tx pgx.Tx, actor Actor, b sandboxRecord, p ptyRecord) error {
		if p.EnvdDispatched {
			if err := checkEnvdAuthority(ctx, tx, actor, b, p); err != nil {
				return err
			}
			if p.Envd.Next <= sequence {
				return unconfirmedInput()
			}
		}
		replay, err = s.readPTYOutput(ctx, tx, actor, b, p, 0)
		return err
	})
	return terminalView(replay, err)
}

func (s *Service) ResizeSandboxPTY(ctx context.Context, cmd Command, sandbox, terminal string, rows, cols int, version *int) (TerminalView, error) {
	if !guestpty.ValidSize(rows, cols) {
		return TerminalView{}, Invalid("Invalid terminal size.")
	}
	generation, err := mutate(ctx, s, cmd, "sandbox.pty.resize", []any{sandbox, terminal, rows, cols, version},
		func(tx pgx.Tx, actor Actor) error { return authorizeSandboxWrite(ctx, tx, actor, sandbox, nil) },
		func(tx pgx.Tx, actor Actor) (int64, error) {
			b, p, err := s.checkPTYMutation(ctx, tx, actor, sandbox, terminal, version)
			if err != nil {
				return 0, err
			}
			if p.EnvdDispatched {
				if err := checkEnvdAuthority(ctx, tx, actor, b, p); err != nil {
					return 0, err
				}
			}
			var generation int64
			err = tx.QueryRow(ctx, `UPDATE runtime_ptys SET resize_generation=resize_generation+1 WHERE tenant_id=$1 AND id=$2
				RETURNING resize_generation`, actor.TenantID, p.ID).Scan(&generation)
			return generation, err
		})
	if err != nil {
		return TerminalView{}, err
	}
	var observed guestpty.State
	err = s.withPTY(ctx, cmd.Actor, sandbox, terminal, func(tx pgx.Tx, actor Actor, b sandboxRecord, p ptyRecord) error {
		if err := checkPTYStatus(b, p, version); err != nil {
			return err
		}
		if err := s.canChangePTY(ctx, tx, actor, b); err != nil {
			return err
		}
		if p.EnvdDispatched && generation < p.ResizeGeneration {
			observed, err = s.readPTYOutput(ctx, tx, actor, b, p, 0)
			return err
		}
		observed, err = s.callPTY(ctx, tx, actor, b, p, guestpty.Request{Action: guestpty.Resize, Rows: rows, Cols: cols, Sequence: generation})
		if err != nil {
			return runtimeProblem(err)
		}
		_, err = tx.Exec(ctx, `UPDATE runtime_ptys SET rows=$3,cols=$4 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, p.ID, observed.Rows, observed.Cols)
		return err
	})
	return terminalView(observed, err)
}

func (s *Service) checkPTYMutation(ctx context.Context, tx pgx.Tx, actor Actor, sandbox, terminal string, version *int) (sandboxRecord, ptyRecord, error) {
	b, err := readOwnSandbox(ctx, tx, actor, sandbox, true)
	if err != nil {
		return b, ptyRecord{}, err
	}
	p, err := readPTYRecord(ctx, tx, actor, sandbox, terminal)
	if err != nil {
		return b, p, err
	}
	if err := checkPTYStatus(b, p, version); err != nil {
		return b, p, err
	}
	return b, p, s.canChangePTY(ctx, tx, actor, b)
}

func checkPTYStatus(b sandboxRecord, p ptyRecord, version *int) error {
	if !p.owns(b) {
		return conflicts("PTY_INCARNATION_CHANGED", "The terminal belongs to a previous Sandbox incarnation.")
	}
	if p.CloseOperation != nil || !p.Opened {
		return conflicts("PTY_CLOSED", "The terminal is not open for changes.")
	}
	if !time.Now().Before(p.Deadline) {
		return conflicts("EXPIRED", "The terminal deadline expired.")
	}
	if version != nil && *version != b.Version {
		return StaleVersion()
	}
	return nil
}

func ptyInputUnverified() *Error {
	return &Error{Code: "PTY_INPUT_PENDING", Message: "The provider has not acknowledged the terminal input sequence.", Status: 503, Retryable: true}
}

func ptyCloseUnverified() *Error {
	return &Error{Code: "PTY_CLOSE_UNVERIFIED", Message: "The terminal process cleanup has not been confirmed.", Status: http.StatusServiceUnavailable, Retryable: true}
}

const ptyCloseOperation = "sandbox.pty.close"

type ptyCloseRequest struct {
	SandboxID string `json:"sandbox_id"`
	Terminal  string `json:"pty_id"`
}

func (s *Service) CloseSandboxPTY(ctx context.Context, cmd Command, sandbox, terminal string, version *int) (Operation, error) {
	return mutate(ctx, s, cmd, ptyCloseOperation, []any{sandbox, terminal, version},
		func(tx pgx.Tx, actor Actor) error { return authorizeSandboxWrite(ctx, tx, actor, sandbox, nil) },
		func(tx pgx.Tx, actor Actor) (Operation, error) {
			b, err := readOwnSandbox(ctx, tx, actor, sandbox, true)
			if err != nil {
				return Operation{}, err
			}
			p, err := readPTYRecord(ctx, tx, actor, sandbox, terminal)
			if err != nil {
				return Operation{}, err
			}
			if version != nil && *version != b.Version {
				return Operation{}, StaleVersion()
			}
			if p.CloseOperation != nil {
				return scanOperation(tx.QueryRow(ctx, `SELECT `+operationFields+` FROM operations o WHERE tenant_id=$1 AND id=$2`,
					actor.TenantID, *p.CloseOperation))
			}
			cmd.Actor = actor
			op, err := enqueueRuntime(ctx, tx, actor, cmd, NewID("op"), b.ProjectID, p.ID, ptyCloseOperation,
				ptyCloseRequest{SandboxID: b.ID, Terminal: p.ID})
			if err != nil {
				return Operation{}, err
			}
			_, err = tx.Exec(ctx, `UPDATE runtime_ptys SET close_operation_id=$3 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, p.ID, op.ID)
			return op, err
		})
}

func (s *Service) processPTYClose(ctx context.Context, job *claim) error {
	request := ptyCloseRequest{}
	if err := json.Unmarshal(job.Payload, &request); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, operationLease/2)
	defer cancel()
	return s.transaction(ctx, func(tx pgx.Tx) error {
		if _, err := lockOperationLease(ctx, tx, job); err != nil {
			return err
		}
		// This receipt can only close the exact resources recorded and
		// authorized at queue time. Revocation must not prevent cleanup.
		owner := job.Command.Actor
		b, err := readSandbox(ctx, tx, Actor{TenantID: owner.TenantID, UserID: owner.UserID, Role: "admin"}, request.SandboxID, true)
		if err != nil {
			return err
		}
		p, err := readPTYRecord(ctx, tx, owner, b.ID, request.Terminal)
		if err != nil {
			return err
		}
		if valueOrEmpty(p.CloseOperation) != job.ID {
			return conflicts("STALE_OPERATION", "The operation does not own this terminal.")
		}
		if p.owns(b) && !sandboxStoppedForPTY(b) {
			state, err := s.callPTY(ctx, tx, owner, b, p, guestpty.Request{Action: guestpty.Close, Rows: p.Rows, Cols: p.Cols})
			if err != nil || !state.EOF || state.State == guestpty.Lost {
				problem := ptyCloseUnverified()
				if job.Attempts < job.MaxAttempts {
					return finishOperation(ctx, tx, job, "pending", problem, time.Second<<min(job.Attempts-1, 6))
				}
				return finishOperation(ctx, tx, job, "failed", problem, 0)
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE runtime_ptys SET closed_at=COALESCE(closed_at,now()) WHERE tenant_id=$1 AND id=$2`,
			owner.TenantID, p.ID); err != nil {
			return err
		}
		return finishOperation(ctx, tx, job, "succeeded", nil, 0)
	})
}

func sandboxStoppedForPTY(b sandboxRecord) bool {
	switch b.State {
	case "KILLED", "DELETED", "STOPPED", "HIBERNATED":
		return true
	default:
		return false
	}
}
