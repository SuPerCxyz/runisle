package platform

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"
)

func TestGitReceivePackets(t *testing.T) {
	ref := "refs/heads/main"
	prefix := gitPacket("# service=git-receive-pack\n") + "0000"
	oid := strings.Repeat("a", 40)
	good := gitPacket(oid + " " + ref + "\x00report-status object-format=sha1\n")
	empty := gitPacket(strings.Repeat("0", 40) + " capabilities^{}\x00report-status\n")
	for _, bad := range []string{"", "0000", good, good + "0000extra", empty + good + "0000", good + good + "0000", strings.Replace(good, "sha1", "sha9", 1) + "0000", gitPacket(oid+" "+ref+"\x00no-status") + "0000"} {
		if _, err := advertisedPushHead([]byte(prefix+bad), ref, "sha1"); err == nil {
			t.Error("accepted invalid advertisement")
		}
	}
	if tip, err := advertisedPushHead([]byte(prefix+good+"0000"), ref, "sha1"); err != nil || tip != oid {
		t.Fatal("valid tip rejected")
	}
	for line, state := range map[string]string{"ok " + ref + "\n": "accepted", "ok refs/heads/other\n": "unknown", "ng " + ref + " denied\n": "rejected"} {
		result := receiveReport([]byte(gitPacket("unpack ok\n")+gitPacket(line)+"0000"), ref)
		if result != state {
			t.Fatalf("report: %s", result)
		}
	}
}

func TestPostgresRepositoryPush(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("use bash scripts/test-control-plane.sh")
	}
	for _, mode := range []string{"published", "unknown", "cancel", "crash", "moved", "revoked", "expired", "rejected", "quota", "rotated", "before-rotation", "missing-authority", "lease-exhaustion"} {
		t.Run(mode, func(t *testing.T) {
			ctx := t.Context()
			f := NewRepositoryPushFixture(t, ctx, dsn)
			s, in := f.Service, f.Input
			cmd := func() Command { return Command{Actor: f.Owner, RequestID: NewID("req"), Key: NewID("test")} }
			assertCode := func(err error, code string) {
				t.Helper()
				var issue *Error
				if !errors.As(err, &issue) || issue.Code != code {
					t.Fatalf("expected %s, got %v", code, err)
				}
			}
			_, err := s.PushRepository(ctx, cmd(), in, nil)
			assertCode(err, "FORBIDDEN")
			plan, err := s.PlanRepositoryPush(ctx, f.Owner, in, &f.Version)
			if err != nil {
				t.Fatal("planning:", err)
			}
			if plan.Expected != strings.Repeat("0", 64) || plan.Head != in.Source || plan.Ref != f.Secret.ID || plan.CredentialVersion != 1 || plan.Bytes < 1 {
				t.Fatal("incomplete plan")
			}
			modified := plan
			modified.Origin += "/switched"
			_, err = s.ApproveRepositoryPush(ctx, cmd(), modified, f.Version)
			assertCode(err, "PREVIEW_CHANGED")
			grant, err := s.ApproveRepositoryPush(ctx, cmd(), plan, f.Version)
			if err != nil {
				t.Fatal("grant:", err)
			}
			if mode == "before-rotation" {
				if _, err = s.RotateRepositorySecret(ctx, cmd(), f.Secret.Ref, 1, "rotate"); err != nil {
					t.Fatal(err)
				}
				status, err := s.WorkspacePushStatus(ctx, f.Owner, in.Workspace, in.Repository)
				if err != nil || status.Grant == nil || !status.Stale {
					t.Fatal("old grant was usable", err)
				}
				_, err = s.PushRepository(ctx, cmd(), in, nil)
				assertCode(err, "STALE_VERSION")
				if _, err = s.RevokeRepositoryPush(ctx, cmd(), in.Project, in.Repository, grant.ID, f.Version); err != nil {
					t.Fatal(err)
				}
				return
			}
			if mode == "published" {
				_, err = s.RevokeRepositoryPush(ctx, cmd(), in.Project, in.Repository, grant.ID, f.Version)
				if err != nil {
					t.Fatal(err)
				}
				_, err = s.PushRepository(ctx, cmd(), in, nil)
				assertCode(err, "FORBIDDEN")
				grant, err = s.ApproveRepositoryPush(ctx, cmd(), plan, f.Version)
				if err != nil {
					t.Fatal(err)
				}
				_, token, err := s.IssueKey(ctx, cmd(), f.Owner.UserID, "second", time.Now().Add(time.Hour))
				if err != nil {
					t.Fatal(err)
				}
				other := cmd()
				other.Actor, err = s.Authenticate(ctx, token)
				if err != nil {
					t.Fatal(err)
				}
				_, err = s.PushRepository(ctx, other, in, nil)
				assertCode(err, "FORBIDDEN")
				changed := in
				changed.Destination = "refs/heads/not-approved"
				_, err = s.PushRepository(ctx, cmd(), changed, nil)
				assertCode(err, "FORBIDDEN")
			}
			request := cmd()
			op, err := s.PushRepository(ctx, request, in, &f.Version)
			if err != nil {
				t.Fatal("enqueue:", err)
			}
			repeat, err := s.PushRepository(ctx, request, in, &f.Version)
			if err != nil || repeat.ID != op.ID {
				t.Fatal("replay:", err)
			}
			_, err = s.PushRepository(ctx, cmd(), in, nil)
			assertCode(err, "FORBIDDEN")
			err = nil
			want, posts := "failed", int32(0)
			switch mode {
			case "published":
				want, posts = "confirmed", 1
			case "unknown":
				f.LoseReply.Store(true)
				want, posts = "unknown", 1
			case "crash":
				want = "unknown"
			case "moved":
				f.Moved.Store(true)
			case "rejected":
				f.Rejected.Store(true)
				want, posts = "rejected", 1
			case "cancel":
				_, err = s.ChangeOperation(ctx, cmd(), op.ID, nil, false)
				want = "cancelled"
			case "missing-authority":
				_, err = s.pool.Exec(ctx, `UPDATE tenant_memberships SET role='member',version=version+1 WHERE tenant_id=$1 AND user_id=$2`, f.Owner.TenantID, f.Owner.UserID)
			case "lease-exhaustion":
				job, err := s.claimOperationKind(ctx, NewID("lease"), operationLease, repositoryPushAction)
				if err != nil || job == nil {
					t.Fatal(err)
				}
				if err = s.armRepositoryPush(ctx, job, plan); err != nil {
					t.Fatal(err)
				}
				_, err = s.pool.Exec(ctx, `UPDATE operations SET attempt_count=max_attempts,lease_until=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2`, f.Owner.TenantID, op.ID)
				if err != nil {
					t.Fatal(err)
				}
				job, err = s.claimOperationKind(ctx, NewID("reclaim"), operationLease, repositoryPushAction)
				if job != nil || err != nil {
					t.Fatal("expired dispatch was reclaimed for sending", err)
				}
				want = "unknown"
			case "quota":
				zero := int64(0)
				_, err = s.SetQuota(ctx, cmd(), 1, TenantQuota{ObjectQuotaBytes: &zero})
			case "rotated":
				_, err = s.RotateRepositorySecret(ctx, cmd(), f.Secret.Ref, 1, "rotate")
			case "revoked":
				_, err = s.RevokeRepositorySecret(ctx, cmd(), f.Secret.Ref, 1)
			case "expired":
				_, err = s.pool.Exec(ctx, `UPDATE operation_policy_grants SET issued_at=now()-interval '10 minutes',expires_at=now()-interval '1 minute' WHERE tenant_id=$1 AND id=$2`, f.Owner.TenantID, grant.ID)
			}
			if err != nil {
				t.Fatal(err)
			}
			if mode != "cancel" && mode != "lease-exhaustion" {
				f.RunOne(t, ctx, op.ID, mode == "crash")
			}
			detail, err := s.RepositoryPushStatus(ctx, f.Owner, in.Repository, op.ID)
			if mode == "missing-authority" {
				assertCode(err, "FORBIDDEN")
				result, err := s.GetOperation(ctx, f.Owner, op.ID)
				if err != nil || result.State != "failed" || f.Posts.Load() != 0 {
					t.Fatal("actor revocation did not fence dispatch", err)
				}
				return
			}
			if err != nil || f.Posts.Load() != posts || detail.State != want {
				result, _ := s.GetOperation(ctx, f.Owner, op.ID)
				t.Fatalf("state=%s want=%s sent=%d err=%v code=%s", detail.State, want, f.Posts.Load(), err, valueOrEmpty(result.ErrorCode))
			}
			if mode == "moved" {
				_, err = s.PlanRepositoryPush(ctx, f.Owner, in, nil)
				assertCode(err, "NON_FAST_FORWARD")
			}
			if mode == "quota" {
				result, err := s.GetOperation(ctx, f.Owner, op.ID)
				if err != nil || valueOrEmpty(result.ErrorCode) != "QUOTA_EXCEEDED" {
					t.Fatal("quota not enforced", err)
				}
			}
			_, err = s.ChangeOperation(ctx, cmd(), op.ID, nil, true)
			assertCode(err, "FORBIDDEN")
			if mode == "unknown" {
				_, err = s.ReconcileRepositoryPush(ctx, cmd(), in.Repository, op.ID)
				if err == nil {
					t.Fatal("reconciliation without readback")
				}
				preview, err := s.ProjectDeletionPreview(ctx, f.Owner, in.Project)
				if err != nil {
					t.Fatal(err)
				}
				blocked := false
				for _, b := range preview.Blockers {
					if b.Kind == "pushes" && b.Count == 1 {
						blocked = true
					}
				}
				if !blocked {
					t.Fatal("unconfirmed delivery permits project purge")
				}
				if _, err = s.RotateRepositorySecret(ctx, cmd(), f.Secret.Ref, 1, "rotate"); err != nil {
					t.Fatal(err)
				}
				f.Unavailable.Store(false)
				detail, err = s.ReconcileRepositoryPush(ctx, cmd(), in.Repository, op.ID)
				if err != nil || detail.State != "confirmed" || f.Posts.Load() != 1 {
					t.Fatal("read-only reconciliation failed", err)
				}
			}
			if detail.State == "confirmed" {
				f.VerifyBranch(t, ctx, in.Destination)
				var audits int
				err = s.pool.QueryRow(ctx, `SELECT count(*) FROM audit_logs WHERE tenant_id=$1 AND actor_id=$2 AND action IN ('repository.push.dispatch','repository.push')`, f.Owner.TenantID, f.Owner.UserID).Scan(&audits)
				if err != nil || audits != 2 {
					t.Fatal("missing dispatch/confirmation audit")
				}
				_, err = s.CreateRepositorySecret(ctx, cmd(), "secondary")
				if err != nil {
					t.Fatal(err)
				}
				noAlias := in
				noAlias.Remote = ""
				_, err = s.PlanRepositoryPush(ctx, f.Owner, noAlias, nil)
				assertCode(err, "AMBIGUOUS_REMOTE")
			}
			if mode == "crash" {
				_, err = s.ApproveRepositoryPush(ctx, cmd(), plan, f.Version)
				if err != nil {
					t.Fatal(err)
				}
				_, err = s.PushRepository(ctx, cmd(), in, nil)
				assertCode(err, "PUSH_PENDING")
			}
		})
	}
}
