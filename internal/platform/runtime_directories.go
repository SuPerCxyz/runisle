package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestarchive"
	"runisle/internal/runtime"
)

type DirectoryInput struct {
	Path      string  `json:"path"`
	Cursor    string  `json:"cursor,omitempty"`
	Limit     int     `json:"limit,omitempty"`
	Wait      int     `json:"wait_seconds,omitempty"`
	Version   *int    `json:"expected_version,omitempty"`
	Recursive bool    `json:"recursive,omitempty"`
	Expected  *string `json:"expected_sha256,omitempty"`
}

type DirectoryPage struct {
	Items []guestarchive.DirectoryEntry `json:"items"`
	Next  *string                       `json:"next_cursor"`
}

func (s *Service) HasDirectories(actor Actor, deletion bool) bool {
	return slices.ContainsFunc(s.tenantRuntimes(actor.TenantID), func(binding RuntimeBinding) bool {
		_, ok := binding.Provider.(runtime.GuestDirectories)
		return ok && runtime.GuestWorkspaceAvailable(binding.Provider) && (!deletion || binding.Provider.Kind() == runtime.NativeKind)
	})
}

func (s *Service) directoryProvider(actor Actor, b sandboxRecord, deletion bool) (runtime.GuestDirectories, error) {
	if b.ParentTestOperation != nil {
		return nil, conflicts("TEST_RUN_MANAGED", "Use the owning TestRun to access its Guest files.")
	}
	if err := b.canExecute(); err != nil {
		return nil, err
	}
	p, err := s.providerFor(actor, b)
	if err != nil {
		return nil, err
	}
	d, ok := p.(runtime.GuestDirectories)
	if !ok || !runtime.GuestWorkspaceAvailable(p) || deletion && p.Kind() != runtime.NativeKind {
		return nil, Unsupported("This runtime cannot perform the requested Guest directory operation.")
	}
	return d, nil
}

func directoryHash(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return hex.EncodeToString(sum[:])
}

func directoryRequest(actor Actor, b sandboxRecord, action string, input DirectoryInput, key string) guestarchive.DirectoryRequest {
	scope := directoryHash(actor.TenantID, actor.UserID, b.ID, b.Readiness.IncarnationID, action, input.Path)
	q := guestarchive.DirectoryRequest{Action: action, Path: input.Path, Scope: scope, Cursor: input.Cursor, Limit: input.Limit,
		Expected: input.Expected, Recursive: input.Recursive}
	if key != "" {
		q.Tag = directoryHash(actor.TenantID, actor.UserID, b.ID, b.Readiness.IncarnationID, action, key)
	}
	return q
}

func (s *Service) directorySnapshot(ctx context.Context, actor Actor, id, action string, input DirectoryInput) (guestarchive.DirectoryResult, error) {
	var out guestarchive.DirectoryResult
	b, err := readOwnSandbox(ctx, s.pool, actor, id, false)
	if err != nil {
		return out, err
	}
	d, err := s.directoryProvider(actor, b, false)
	if err != nil {
		return out, err
	}
	q := directoryRequest(actor, b, action, input, "")
	if !q.Valid() {
		return out, Invalid("Invalid Guest directory path, limit or cursor.")
	}
	read, cancel := context.WithDeadline(ctx, b.activityDeadline())
	defer cancel()
	out, err = d.GuestDirectory(read, b.ref(), q)
	if err != nil {
		return out, runtimeProblem(err)
	}
	return out, nil
}

func (s *Service) ListSandboxFiles(ctx context.Context, actor Actor, id string, input DirectoryInput) (DirectoryPage, error) {
	if input.Limit == 0 {
		input.Limit = 50
	}
	result, err := s.directorySnapshot(ctx, actor, id, "list", input)
	return DirectoryPage{Items: result.Items, Next: result.Next}, err
}

func (s *Service) WatchSandboxDirectory(ctx context.Context, actor Actor, id string, input DirectoryInput) (SandboxEventPage, error) {
	page := SandboxEventPage{Items: []SandboxEvent{}}
	if input.Wait < 0 || input.Wait > 30 {
		return page, Invalid("Directory watches wait at most 30 seconds.")
	}
	input.Limit = 1
	deadline := time.Now().Add(time.Duration(input.Wait) * time.Second)
	for {
		result, err := s.directorySnapshot(ctx, actor, id, "watch", input)
		if err != nil {
			return page, err
		}
		if result.Next == nil {
			return page, conflicts("GUEST_FILE_UNVERIFIED", "Missing directory observation cursor.")
		}
		page.NextCursor = result.Next
		if result.Changed {
			page.Items = append(page.Items, SandboxEvent{ID: "change-" + directoryHash(input.Cursor, *result.Next),
				OccurredAt: time.Now().UTC(), Type: "directory.changed", Message: input.Path})
		}
		if result.Changed || input.Cursor == "" || !time.Now().Before(deadline) {
			return page, nil
		}
		select {
		case <-ctx.Done():
			return SandboxEventPage{}, ctx.Err()
		case <-time.After(min(time.Until(deadline), time.Second)):
		}
		// Reauthorize every subsequent sample. A long poll does not pin a revoked key.
		if err := s.transaction(ctx, func(tx pgx.Tx) error {
			var err error
			actor, err = currentActor(ctx, tx, actor)
			return err
		}); err != nil {
			return SandboxEventPage{}, err
		}
	}
}

func (s *Service) writableDirectory(ctx context.Context, tx pgx.Tx, actor Actor, b sandboxRecord, deletion bool) (runtime.GuestDirectories, error) {
	d, err := s.directoryProvider(actor, b, deletion)
	if err != nil {
		return nil, err
	}
	if b.WorkspaceID != nil {
		if err := taskWorkspaceWritable(ctx, tx, actor.TenantID, *b.WorkspaceID); err != nil {
			return nil, err
		}
		if err := b.verifyWorkspaceFence(ctx, tx, actor, true); err != nil {
			return nil, err
		}
	}
	return d, nil
}

func (s *Service) MakeSandboxDirectory(ctx context.Context, cmd Command, id string, input DirectoryInput) (guestarchive.DirectoryEntry, error) {
	var empty guestarchive.DirectoryEntry
	if !guestarchive.DirectoryPath(input.Path) || input.Path == "." {
		return empty, Invalid("A new directory must be inside the authorized workspace.")
	}
	return mutate(ctx, s, cmd, "sandbox.directory.make", []any{id, input},
		func(tx pgx.Tx, actor Actor) error { return authorizeSandboxWrite(ctx, tx, actor, id, nil) },
		func(tx pgx.Tx, actor Actor) (guestarchive.DirectoryEntry, error) {
			b, err := readOwnSandbox(ctx, tx, actor, id, true)
			if err != nil {
				return empty, err
			}
			if input.Version != nil && b.Version != *input.Version {
				return empty, StaleVersion()
			}
			if err := runtimeBusy(ctx, tx, actor, b); err != nil {
				return empty, err
			}
			d, err := s.writableDirectory(ctx, tx, actor, b, false)
			if err != nil {
				return empty, err
			}
			q := directoryRequest(actor, b, "mkdir", input, cmd.Key)
			if !q.Valid() {
				return empty, Invalid("Invalid Guest directory creation request.")
			}
			write, cancel := context.WithDeadline(ctx, b.activityDeadline())
			defer cancel()
			result, err := d.GuestDirectory(write, b.ref(), q)
			if err != nil {
				return empty, runtimeProblem(err)
			}
			if len(result.Items) != 1 || result.Items[0].Path != q.Path || result.Items[0].Type != "directory" {
				return empty, conflicts("GUEST_FILE_UNVERIFIED", "The Guest did not confirm the requested directory.")
			}
			if err := recordSandboxActivity(ctx, tx, actor.TenantID, id, true); err != nil {
				return empty, err
			}
			return result.Items[0], record(ctx, tx, cmd, &b.ProjectID, nil, "sandbox.directory.make", id, "created")
		})
}

const deleteFileOperation = "sandbox.file.delete"

type deleteFileRequest struct {
	SandboxID   string                        `json:"sandbox_id"`
	Incarnation string                        `json:"incarnation"`
	Owner       int64                         `json:"owner"`
	Request     guestarchive.DirectoryRequest `json:"request"`
}

func authorizeFileDelete(ctx context.Context, tx pgx.Tx, actor Actor, id string) error {
	if err := requireAdmin(tx, actor); err != nil {
		return err
	}
	return authorizeSandboxWrite(ctx, tx, actor, id, nil)
}

func (s *Service) DeleteSandboxFile(ctx context.Context, cmd Command, id string, input DirectoryInput) (Operation, error) {
	if !guestarchive.DirectoryPath(input.Path) || input.Path == "." {
		return Operation{}, Invalid("Select a permitted file or directory inside the Guest workspace.")
	}
	return mutate(ctx, s, cmd, deleteFileOperation, []any{id, input},
		func(tx pgx.Tx, actor Actor) error { return authorizeFileDelete(ctx, tx, actor, id) },
		func(tx pgx.Tx, actor Actor) (Operation, error) {
			b, err := readOwnSandbox(ctx, tx, actor, id, true)
			if err != nil {
				return Operation{}, err
			}
			if input.Version != nil && b.Version != *input.Version {
				return Operation{}, StaleVersion()
			}
			if err := runtimeBusy(ctx, tx, actor, b); err != nil {
				return Operation{}, err
			}
			if _, err := s.writableDirectory(ctx, tx, actor, b, true); err != nil {
				return Operation{}, err
			}
			opID := NewID("op")
			q := directoryRequest(actor, b, "delete", input, opID)
			if !q.Valid() {
				return Operation{}, Invalid("Invalid Guest delete request.")
			}
			op, err := enqueueRuntime(ctx, tx, actor, cmd, opID, b.ProjectID, b.ID, deleteFileOperation, deleteFileRequest{b.ID, b.Readiness.IncarnationID, b.Ownership, q})
			if err != nil {
				return Operation{}, err
			}
			_, err = tx.Exec(ctx, `UPDATE runtime_sandboxes SET active_operation_id=$3,version=version+1 WHERE tenant_id=$1 AND id=$2`, actor.TenantID, id, opID)
			return op, err
		})
}

func (s *Service) processFileDelete(ctx context.Context, job *claim) error {
	var payload deleteFileRequest
	if err := json.Unmarshal(job.Payload, &payload); err != nil || !payload.Request.Valid() || payload.Request.Action != "delete" {
		return Invalid("Invalid persisted file deletion.")
	}
	return s.transaction(ctx, func(tx pgx.Tx) error {
		state, err := lockOperationLease(ctx, tx, job)
		if err != nil {
			return err
		}
		if state == "cancel_requested" {
			return finishOperation(ctx, tx, job, "cancelled", nil, 0)
		}
		actor, err := currentActor(ctx, tx, job.Command.Actor)
		if err != nil {
			return err
		}
		if err := authorizeFileDelete(ctx, tx, actor, payload.SandboxID); err != nil {
			return err
		}
		b, err := readOwnSandbox(ctx, tx, actor, payload.SandboxID, true)
		if err != nil {
			return err
		}
		if b.ActiveOperation != job.ID || b.Readiness.IncarnationID != payload.Incarnation || b.Ownership != payload.Owner {
			return conflicts("STALE_OPERATION", "File deletion lost its original Guest.")
		}
		d, err := s.writableDirectory(ctx, tx, actor, b, true)
		if err != nil {
			return err
		}
		write, cancel := context.WithDeadline(ctx, minDeadline(b.activityDeadline(), time.Now().Add(operationLease/2)))
		defer cancel()
		result, err := d.GuestDirectory(write, b.ref(), payload.Request)
		if err != nil {
			return runtimeProblem(err)
		}
		if len(result.Items) != 1 || result.Items[0].Path != payload.Request.Path {
			return conflicts("GUEST_FILE_UNVERIFIED", "The Guest did not confirm file deletion.")
		}
		if err := recordSandboxActivity(ctx, tx, actor.TenantID, b.ID, true); err != nil {
			return err
		}
		if err := record(ctx, tx, job.Command, &b.ProjectID, &job.ID, deleteFileOperation, b.ID, "deleted"); err != nil {
			return err
		}
		return finishOperation(ctx, tx, job, "succeeded", nil, 0)
	})
}
