package platform

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/guestarchive"
	"runisle/internal/repobroker"
	"runisle/internal/runtime"
)

// Only IDs and authorization versions are bound. A restart is required after
// enable or rotation. Deletion cascades to bindings, never to working trees.
func bindRepositories(ctx context.Context, tx pgx.Tx, c guestDelivery) error {
	if _, err := tx.Exec(ctx, "DELETE FROM sandbox_repository_bindings WHERE tenant_id=$1 AND sandbox_id=$2", c.TenantID, c.SandboxID); err != nil {
		return err
	}
	if c.owner == "" || !c.NetworkEnabled {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO sandbox_repository_bindings(tenant_id,sandbox_id,user_id,access_id,access_version)
 SELECT tenant_id,$2,user_id,id,version FROM personal_repository_access
 WHERE tenant_id=$1 AND user_id=$3 AND project_id=$4 AND enabled`, c.TenantID, c.SandboxID, c.owner, c.ProjectID)
	return err
}

type GuestRepositoryInput struct {
	Access    string `json:"access_id"`
	Version   int    `json:"expected_version"`
	Ref       string `json:"ref"`
	Directory string `json:"directory"`
}
type GuestRepositoryResult struct {
	ID        string `json:"operation_id"`
	Sandbox   string `json:"sandbox_id"`
	Commit    string `json:"commit"`
	Directory string `json:"directory"`
	Digest    string `json:"bundle_sha256"`
	Size      int    `json:"size_bytes"`
	Clean     bool   `json:"clean"`
}

var checkoutPath = regexp.MustCompile("^[A-Za-z0-9_][A-Za-z0-9_.-]{0,79}$")

const repositoryImport = "sandbox.repository.import"

func repositoryRequest(ctx context.Context, tx pgx.Tx, a Actor, b sandboxRecord, input GuestRepositoryInput) (repobroker.FetchRequest, error) {
	var q repobroker.FetchRequest
	if !b.IsOwner || !supportsSettings(b) {
		return q, Forbidden()
	}
	if err := b.canExecute(); err != nil {
		return q, err
	}
	if err := runtimeBusy(ctx, tx, a, b); err != nil {
		return q, err
	}
	g, err := scanAccess(tx.QueryRow(ctx, "SELECT "+accessColumns+" FROM personal_repository_access WHERE tenant_id=$1 AND user_id=$2 AND project_id=$3 AND id=$4 FOR SHARE", a.TenantID, a.UserID, b.ProjectID, input.Access))
	if err != nil {
		return q, err
	}
	if !g.Enabled {
		return q, Forbidden()
	}
	if g.Version != input.Version {
		return q, StaleVersion()
	}
	var version int
	err = tx.QueryRow(ctx, `SELECT g.credential_version,g.ciphertext FROM personal_repository_access g
 JOIN sandbox_repository_bindings s ON (g.tenant_id,g.user_id,g.id,g.version)=(s.tenant_id,s.user_id,s.access_id,s.access_version)
 WHERE g.tenant_id=$1 AND g.user_id=$2 AND g.id=$3 AND s.sandbox_id=$4 AND g.enabled`, a.TenantID, a.UserID, input.Access, b.ID).Scan(&version, &q.Ciphertext)
	if err == pgx.ErrNoRows {
		return q, conflicts("REPOSITORY_NOT_BOUND", "Restart the sandbox to bind the current repository grant.")
	}
	if err != nil {
		return q, err
	}
	r, err := readGuestSettings(ctx, tx, a.TenantID, b.ID)
	if err != nil {
		return q, err
	}
	p, err := readProjectOutbound(ctx, tx, a.TenantID, b.ProjectID)
	if err != nil {
		return q, err
	}
	if !p.Enabled || !r.NIC || r.Applied != "applied" || r.Lease == nil || time.Until(*r.Lease) < 10*time.Second {
		return q, Forbidden()
	}
	var authorized, active bool
	if err = tx.QueryRow(ctx, guestAuthority, a.TenantID, b.ID, r.Generation).Scan(&authorized, &active); err != nil {
		return q, visibleError(err)
	}
	if !authorized || !active {
		return q, Forbidden()
	}
	q.Identity = g.identity(a, version)
	q.Ref = input.Ref
	q.Network = runtime.GuestConfig{TenantID: a.TenantID, ProjectID: b.ProjectID, SandboxID: b.ID, NetworkEnabled: true, Project: p.Outbound, User: r.Policy, Generation: r.Generation, LeaseUntil: minDeadline(*r.Lease, b.activityDeadline())}
	return q, nil
}
func fetchError(e error) error {
	switch e {
	case repobroker.ErrDenied:
		return Forbidden()
	case repobroker.ErrHost:
		return conflicts("REPOSITORY_HOST_MISMATCH", "The pinned repository host did not match.")
	case repobroker.ErrLimit:
		return &Error{Code: "REPOSITORY_TOO_LARGE", Status: 422, Message: "Git bundle exceeds the Guest transfer limit."}
	case repobroker.ErrFetch:
		return &Error{Code: "REPOSITORY_FETCH_FAILED", Status: 422, Message: "Read-only repository import failed. Check access, destination and ref."}
	default:
		return brokerProblem(e)
	}
}

// Fetch outside ordinary mutation locks, so a long remote read cannot prevent
// revocation. Recheck the actor, grant, boot identity and network before any
// Guest write. Idempotent replays return the original receipt without fetching.
func (s *Service) ImportGuestRepository(ctx context.Context, cmd Command, id string, in GuestRepositoryInput) (GuestRepositoryResult, error) {
	var empty GuestRepositoryResult
	if !ValidID(id) || !ValidID(in.Access) || in.Version < 1 || !repobroker.ValidRef(in.Ref) || !checkoutPath.MatchString(in.Directory) {
		return empty, Invalid("Specify a grant version, an exact Git ref and a new directory name.")
	}
	if cmd.Console {
		return empty, Forbidden()
	}
	var req repobroker.FetchRequest
	var before sandboxRecord
	var provider runtime.Provider
	var bundle repobroker.Bundle
	fetchNeeded := errors.New("fetch required")
	authorize := func(tx pgx.Tx, a Actor) error { return authorizeGuestWrite(ctx, tx, a, id, nil) }
	phase := func(tx pgx.Tx, a Actor) (GuestRepositoryResult, error) {
		b, err := readOwnSandbox(ctx, tx, a, id, true)
		if err != nil {
			return empty, err
		}
		q, err := repositoryRequest(ctx, tx, a, b, in)
		if err != nil {
			return empty, err
		}
		if bundle.Data == nil {
			before, req = b, q
			provider, err = s.providerFor(a, b)
			if err != nil {
				return empty, err
			}
			if _, err = s.filesFor(a, b); err != nil {
				return empty, err
			}
			return empty, fetchNeeded
		}
		if !sameImport(before, b, req, q) {
			return empty, StaleVersion()
		}
		quota, err := lockStorageBudget(ctx, tx, a.TenantID)
		if err != nil {
			return empty, err
		}
		if err = reserveStorageBytes(ctx, tx, a.TenantID, quota, int64(len(bundle.Data)), false); err != nil {
			return empty, err
		}
		return s.checkout(ctx, tx, a, cmd, b, provider, in, bundle)
	}
	input := []any{id, in}
	result, err := mutate(ctx, s, cmd, repositoryImport, input, authorize, phase)
	if !errors.Is(err, fetchNeeded) {
		return result, err
	}
	if err = checkGuestGit(ctx, provider, before, in.Directory); err != nil {
		return empty, err
	}
	bundle, err = s.readRepository(ctx, cmd.Actor, before, in, req)
	if err != nil {
		return empty, err
	}
	defer clear(bundle.Data)
	return mutate(ctx, s, cmd, repositoryImport, input, authorize, phase)
}
func sameImport(before, b sandboxRecord, req, q repobroker.FetchRequest) bool {
	return b.ref() == before.ref() && b.Ownership == before.Ownership && b.Readiness.IncarnationID == before.Readiness.IncarnationID && q.Network.Generation == req.Network.Generation && q.Identity == req.Identity
}

// Observe revocation during remote I/O. No database transaction spans the
// network read. Delivery repeats all checks under the mutation locks.
func (s *Service) readRepository(ctx context.Context, actor Actor, before sandboxRecord, in GuestRepositoryInput, req repobroker.FetchRequest) (repobroker.Bundle, error) {
	read, cancel := context.WithCancel(ctx)
	defer cancel()
	check := func() error {
		probe, stop := context.WithTimeout(read, time.Second)
		defer stop()
		return s.transaction(probe, func(tx pgx.Tx) error {
			a, e := currentActor(probe, tx, actor)
			if e != nil {
				return e
			}
			if e = authorizeGuestWrite(probe, tx, a, before.ID, nil); e != nil {
				return e
			}
			b, e := readOwnSandbox(probe, tx, a, before.ID, true)
			if e != nil {
				return e
			}
			q, e := repositoryRequest(probe, tx, a, b, in)
			if e != nil {
				return e
			}
			if !sameImport(before, b, req, q) {
				return StaleVersion()
			}
			return nil
		})
	}
	if err := check(); err != nil {
		return repobroker.Bundle{}, err
	}
	done := make(chan error, 1)
	go func() {
		tick := time.NewTicker(250 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case <-read.Done():
				done <- nil
				return
			case <-tick.C:
				if err := check(); err != nil {
					if read.Err() != nil {
						done <- nil
						return
					}
					done <- err
					cancel()
					return
				}
			}
		}
	}()
	b, e := repobroker.Fetch(read, req)
	cancel()
	if err := <-done; err != nil {
		clear(b.Data)
		return repobroker.Bundle{}, err
	}
	if e != nil {
		return repobroker.Bundle{}, fetchError(e)
	}
	return b, nil
}

func checkGuestGit(ctx context.Context, p runtime.Provider, b sandboxRecord, target string) error {
	r, e := p.Exec(ctx, b.ref(), runtime.Command{Tag: NewID("git"), Executable: "/bin/sh", Args: []string{"-c", `[ ! -e "$1" ] && [ ! -L "$1" ] || exit 40; exec /usr/bin/git --version`, "check", target}, Directory: "/workspace", Timeout: 2 * time.Second})
	if e != nil {
		return runtimeProblem(e)
	}
	if r.Code == 40 {
		return conflicts("DIRECTORY_EXISTS", "Choose an unused directory.")
	}
	if r.Code != 0 || !strings.HasPrefix(r.Stdout, "git version ") {
		return Unsupported("A Git-enabled Native image is required.")
	}
	return nil
}

// All variable input is positional. No credential, remote URL or user Git
// configuration enters the import process. mkdir is the no-clobber boundary.
const checkoutScript = `set -eu
umask 077
export GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_ALLOW_PROTOCOL=file GIT_TERMINAL_PROMPT=0 GIT_NO_REPLACE_OBJECTS=1
mkdir "$1" || exit 40
cd "$1"
git_safe() { /usr/bin/git -c core.hooksPath=/dev/null -c core.fsmonitor=false "$@"; }
git_safe init --quiet --template= --object-format=sha1
git_safe -c fetch.fsckObjects=true fetch --quiet --no-auto-maintenance --no-tags --no-recurse-submodules --no-write-fetch-head "/workspace/$2" refs/heads/imported:refs/heads/imported
test "$(git_safe rev-parse --verify refs/heads/imported^{commit})" = "$3"
git_safe checkout --quiet --detach "$3"
test "$(git_safe rev-parse HEAD)" = "$3"
state="$(git_safe status --porcelain --untracked-files=all)"
test -z "$state"
printf '%s\n' "$3"`

func (s *Service) checkout(ctx context.Context, tx pgx.Tx, a Actor, cmd Command, b sandboxRecord, p runtime.Provider, in GuestRepositoryInput, pack repobroker.Bundle) (GuestRepositoryResult, error) {
	var empty GuestRepositoryResult
	dir, ok := p.(runtime.GuestDirectories)
	if !ok {
		return empty, Unsupported("Protected file cleanup is unavailable.")
	}
	scratch := NewID("transfer") + ".bundle"
	digest := guestarchive.FileDigest(pack.Data)
	if _, _, err := s.applyGuestWrite(ctx, tx, a, cmd, b.ID, repositoryImport, a.KeyID, SandboxFileInput{Path: scratch}, pack.Data); err != nil {
		return empty, err
	}
	r, e := p.Exec(ctx, b.ref(), runtime.Command{Tag: NewID("git"), Executable: "/bin/sh", Args: []string{"-c", checkoutScript, "checkout", in.Directory, scratch, pack.Commit}, Directory: "/workspace", Timeout: 8 * time.Second})
	cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer stop()
	_, err := dir.GuestDirectory(cleanup, b.ref(), guestarchive.DirectoryRequest{Action: "delete", Path: scratch, Expected: &digest, Scope: guestarchive.FileDigest([]byte(b.ID)), Tag: guestarchive.FileDigest([]byte(scratch))})
	if err != nil {
		return empty, conflicts("REPOSITORY_CLEANUP_FAILED", "Verify the temporary bundle and working tree before retrying.")
	}
	if e != nil {
		return empty, runtimeProblem(e)
	}
	if r.Code == 40 {
		return empty, conflicts("DIRECTORY_EXISTS", "Choose an unused directory.")
	}
	if r.Code != 0 || r.TimedOut || r.Truncated || strings.TrimSpace(r.Stdout) != pack.Commit {
		return empty, conflicts("CHECKOUT_UNVERIFIED", "Check the destination and Guest Git capabilities.")
	}
	op, err := completedSandboxOperation(ctx, tx, cmd, b, repositoryImport)
	if err != nil {
		return empty, err
	}
	return GuestRepositoryResult{op.ID, b.ID, pack.Commit, in.Directory, digest, len(pack.Data), true}, nil
}
