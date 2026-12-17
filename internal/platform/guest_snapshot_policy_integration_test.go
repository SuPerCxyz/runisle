package platform

import (
	"errors"
	"testing"
)

func TestGuestSnapshotBlockingDistinguishesOutbound(t *testing.T) {
	s, ctx, cmd, project, _ := storageFixture(t)
	actor := cmd.Actor
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	const id = "sandbox_snapshot_policy"
	exec(`INSERT INTO operations(tenant_id,id,user_id,key_id,project_id,kind,request_id,payload,status)
		VALUES($1,'op-snapshot-policy',$2,$3,$4,'sandbox.create','req','{}','succeeded')`, actor.TenantID, actor.UserID, actor.KeyID, project.ID)
	exec(`INSERT INTO runtime_sandboxes(tenant_id,id,project_id,name,runtime_instance_id,provider_kind,provider_identity,
		template_revision_id,build_ref,build_marker_sha256,incarnation_id,creation_key,active_operation_id,hard_expires_at,
		inactivity_owner,inactivity_policy_enabled,idle_action,created_at,state)
		VALUES($1,$2,$3,$2,'snapshot-policy-host','native_firecracker','identity','snapshot-policy-template','build','marker','inc',
		'create-snapshot-policy','op-snapshot-policy',now()+interval '1 hour',$4,true,'stop',now(),'RUNNING')`,
		actor.TenantID, id, project.ID, actor.UserID)
	policy := `{"mode":"business","allow":[],"deny":[]}`
	exec(`INSERT INTO sandbox_guest_settings(tenant_id,sandbox_id,project_id,version,configured_by,files,policy,last_files,nic_enabled,outbound_policy_id,applied_state)
		VALUES($1,$2,$3,1,$4,'[]',$5,'{}',false,'outpol_public','applied')`, actor.TenantID, id, project.ID, actor.UserID, policy)

	check := func(snapshotBlocks, anyBlocks bool) {
		t.Helper()
		got, err := guestBlocksSnapshots(ctx, s.pool, actor.TenantID, id)
		if err != nil || got != snapshotBlocks {
			t.Fatalf("snapshot blocks=%t, got %t err=%v", snapshotBlocks, got, err)
		}
		got, err = guestBlocksAnySettings(ctx, s.pool, actor.TenantID, id)
		if err != nil || got != anyBlocks {
			t.Fatalf("any settings blocks=%t, got %t err=%v", anyBlocks, got, err)
		}
		if snapshotBlocks {
			var problem *Error
			if err := rejectSnapshotGuest(ctx, s.pool, actor.TenantID, id); !errors.As(err, &problem) || problem.Code != "UNSUPPORTED_CAPABILITY" {
				t.Fatalf("snapshot reject did not block: %v", err)
			}
		} else if err := rejectSnapshotGuest(ctx, s.pool, actor.TenantID, id); err != nil {
			t.Fatalf("snapshot-only check rejected outbound-only Guest: %v", err)
		}
	}
	check(false, true)
	if err := rejectConfiguredGuest(ctx, s.pool, actor.TenantID, id); err == nil {
		t.Fatal("strict attach/fork check allowed outbound settings")
	}

	exec(`UPDATE sandbox_guest_settings SET files='[{"path":".gitconfig","sha256":"x"}]' WHERE tenant_id=$1 AND sandbox_id=$2`, actor.TenantID, id)
	check(true, true)
	exec(`UPDATE sandbox_guest_settings SET files='[]',last_files='{".gitconfig":"hash"}' WHERE tenant_id=$1 AND sandbox_id=$2`, actor.TenantID, id)
	check(true, true)
	exec(`UPDATE sandbox_guest_settings SET last_files='{}',policy='{"mode":"disabled","allow":[],"deny":[]}',nic_enabled=false,outbound_policy_id='outpol_offline' WHERE tenant_id=$1 AND sandbox_id=$2`, actor.TenantID, id)
	check(false, false)

	exec(`INSERT INTO sandbox_personal_settings(tenant_id,sandbox_id,inherit_personal,variables,exclude_files,exclude_variables,applied_version,applied_env)
		VALUES($1,$2,true,'[]','[]','[]',0,'{}')`, actor.TenantID, id)
	check(false, false)
	exec(`UPDATE sandbox_personal_settings SET applied_env='{"LANG":"C"}' WHERE tenant_id=$1 AND sandbox_id=$2`, actor.TenantID, id)
	check(true, true)
	exec(`UPDATE sandbox_personal_settings SET applied_env='{}',variables='[{"Name":"LANG","Value":"C","Enabled":true}]' WHERE tenant_id=$1 AND sandbox_id=$2`, actor.TenantID, id)
	check(true, true)
}
