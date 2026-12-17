package platform

import (
	"errors"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"slices"
	"testing"
)

func TestVMDeletionStates(t *testing.T) {
	for _, state := range []string{"uploading", "queued", "building", "verifying", "verified", "published", "disabled", "revoked", "failed", "cancelled", "deleting", "delete_failed", "deleted"} {
		v := vmRow{tenant: "tenant", VMImage: VMImage{State: state, Kind: "custom", Owner: "owner"}}
		for _, role := range []string{"admin", "member", "viewer"} {
			a := Actor{TenantID: "tenant", UserID: "owner", Role: role}
			want := role == "admin" && slices.Contains([]string{"verified", "disabled", "revoked", "failed", "cancelled", "delete_failed"}, state)
			if slices.Contains(v.actions(a), "delete") != want {
				t.Fatalf("permission %s %s", state, role)
			}
			v.cleanup = true
			if v.canDelete() {
				t.Fatal("cleanup race")
			}
			v.cleanup = false
		}
	}
}

// The database is an isolated migrated test database. A second transaction
// proves that admission and withdrawal cannot pass each other unnoticed.
func TestVMDeletionReferences(t *testing.T) {
	s, ctx, cmd, p, _ := storageFixture(t)
	a := cmd.Actor
	id := "vmimg_references"
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO vm_image_revisions(tenant_id,id,image_id,revision,kind,owner_id,actor_id,key_id,state,document,script_sha256,reservation,current_release)
 VALUES($1,$2,'vmseries_test',1,'base',$3,$3,$4,'published','{"template_revision_id":"vmimg_references","kind":"base","name":"fixture"}',repeat('a',64),0,true)`, a.TenantID, id, a.UserID, a.KeyID)
	create, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer create.Rollback(ctx)
	if err = lockNewVMReference(ctx, create, a.TenantID, id); err != nil {
		t.Fatal(err)
	}
	var pgErr *pgconn.PgError
	if _, err = s.pool.Exec(ctx, `SELECT id FROM vm_image_revisions WHERE tenant_id=$1 AND id=$2 FOR UPDATE NOWAIT`, a.TenantID, id); !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatal("admission did not lock the revision", err)
	}
	if err = create.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE vm_image_revisions SET current_release=false,state='disabled' WHERE tenant_id=$1 AND id=$2`, a.TenantID, id)
	exec(`INSERT INTO operations(tenant_id,id,user_id,key_id,project_id,kind,request_id,payload,status)VALUES($1,'op',$2,$3,$4,'sandbox.create','req','{}','succeeded')`, a.TenantID, a.UserID, a.KeyID, p.ID)
	exec(`INSERT INTO runtime_sandboxes(tenant_id,id,project_id,name,runtime_instance_id,provider_kind,provider_identity,template_revision_id,build_ref,build_marker_sha256,incarnation_id,creation_key,active_operation_id,hard_expires_at)
 VALUES($1,'box',$2,'box','host','native_firecracker','identity',$3,'build','marker','inc','create','op',now()+interval '1 hour')`, a.TenantID, p.ID, id)
	check := func(kind string, expected bool) {
		t.Helper()
		d, e := s.VMDeletionPreview(ctx, a, id)
		if e != nil || slices.Contains(d.Blockers, kind) != expected {
			t.Fatal(kind, expected, d.Blockers, e)
		}
	}
	for _, state := range []string{"PENDING", "RUNNING", "PAUSED", "KILLED", "STOPPED", "HIBERNATED"} {
		exec(`UPDATE runtime_sandboxes SET state=$2 WHERE tenant_id=$1 AND id='box'`, a.TenantID, state)
		check("sandbox", true)
	}
	exec(`INSERT INTO runtime_native_snapshots(tenant_id,id,sandbox_id,source_incarnation_id,manifest)VALUES($1,'snap','box','inc','{}')`, a.TenantID)
	check("snapshot", true)
	exec(`UPDATE runtime_native_snapshots SET restored_incarnation_id='new' WHERE tenant_id=$1 AND id='snap'`, a.TenantID)
	check("snapshot", false)
	exec(`UPDATE runtime_sandboxes SET state='DELETED' WHERE tenant_id=$1 AND id='box'`, a.TenantID)
	check("sandbox", false)
	exec(`UPDATE vm_image_revisions SET state='deleting' WHERE tenant_id=$1 AND id=$2`, a.TenantID, id)
	if err = s.transaction(ctx, func(tx pgx.Tx) error { return lockNewVMReference(ctx, tx, a.TenantID, id) }); err == nil {
		t.Fatal("admitted deletion race")
	}
}
