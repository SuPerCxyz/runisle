package platform

import (
	"errors"
	"testing"
	"time"
)

func TestSandboxListOrderAndPagination(t *testing.T) {
	s, ctx, cmd, project, _ := storageFixture(t)
	a := cmd.Actor
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	insert := func(tenant, user, keyID, projectID, id string, created time.Time) {
		t.Helper()
		op := "op-" + id
		exec(`INSERT INTO operations(tenant_id,id,user_id,key_id,project_id,kind,request_id,payload,status)
			VALUES($1,$2,$3,$4,$5,'sandbox.create','req','{}','succeeded')`, tenant, op, user, keyID, projectID)
		exec(`INSERT INTO runtime_sandboxes(tenant_id,id,project_id,name,runtime_instance_id,provider_kind,provider_identity,
			template_revision_id,build_ref,build_marker_sha256,incarnation_id,creation_key,active_operation_id,hard_expires_at,
			inactivity_owner,inactivity_policy_enabled,idle_action,created_at)
			VALUES($1,$2,$3,$2,'list-host','native_firecracker','identity','list-template','build','marker','inc-'||$2,
			'create-'||$2,$4,now()+interval '1 hour',$5,true,'stop',$6)`,
			tenant, id, projectID, op, user, created)
	}
	base := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	insert(a.TenantID, a.UserID, a.KeyID, project.ID, "sandbox_new", base.Add(4*time.Second))
	insert(a.TenantID, a.UserID, a.KeyID, project.ID, "sandbox_tie_z", base.Add(2*time.Second))
	insert(a.TenantID, a.UserID, a.KeyID, project.ID, "sandbox_tie_a", base.Add(2*time.Second))
	insert(a.TenantID, a.UserID, a.KeyID, project.ID, "sandbox_old", base.Add(time.Second))

	foreign, _, err := s.Bootstrap(ctx, NewID("foreign"), "Foreign", "Other")
	if err != nil {
		t.Fatal(err)
	}
	foreignProject, err := s.CreateProject(ctx, Command{Actor: foreign, RequestID: NewID("req"), Key: "foreign-project"}, CreateProject{Name: "Foreign"})
	if err != nil {
		t.Fatal(err)
	}
	insert(foreign.TenantID, foreign.UserID, foreign.KeyID, foreignProject.ID, "sandbox_foreign", base.Add(5*time.Second))

	first, err := s.ListSandboxes(ctx, a, SandboxFilter{Limit: 2})
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Items) != 2 || first.Items[0].ID != "sandbox_new" || first.Items[1].ID != "sandbox_tie_z" || first.NextCursor == nil || *first.NextCursor != "sandbox_tie_z" {
		t.Fatalf("unexpected first page: %+v", first)
	}
	second, err := s.ListSandboxes(ctx, a, SandboxFilter{Limit: 2, Cursor: *first.NextCursor})
	if err != nil {
		t.Fatal(err)
	}
	if len(second.Items) != 2 || second.Items[0].ID != "sandbox_tie_a" || second.Items[1].ID != "sandbox_old" || second.NextCursor != nil {
		t.Fatalf("unexpected second page: %+v", second)
	}
	missing, err := s.ListSandboxes(ctx, a, SandboxFilter{Limit: 10, Cursor: "sandbox_missing"})
	if err != nil || len(missing.Items) != 0 || missing.NextCursor != nil {
		t.Fatalf("missing cursor leaked rows: %+v %v", missing, err)
	}
	foreignCursor, err := s.ListSandboxes(ctx, a, SandboxFilter{Limit: 10, Cursor: "sandbox_foreign"})
	if err != nil || len(foreignCursor.Items) != 0 || foreignCursor.NextCursor != nil {
		t.Fatalf("foreign cursor leaked rows: %+v %v", foreignCursor, err)
	}
	own, err := s.ListSandboxes(ctx, foreign, SandboxFilter{Limit: 10})
	if err != nil || len(own.Items) != 1 || own.Items[0].ID != "sandbox_foreign" {
		t.Fatalf("foreign tenant isolation failed: %+v %v", own, err)
	}
	if _, err := s.ListSandboxes(ctx, a, SandboxFilter{Limit: 10, Cursor: "../invalid"}); err == nil {
		t.Fatal("invalid cursor accepted")
	} else {
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "INVALID_ARGUMENT" {
			t.Fatalf("invalid cursor error mismatch: %v", err)
		}
	}
}
