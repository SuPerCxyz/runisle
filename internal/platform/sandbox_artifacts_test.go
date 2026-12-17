package platform

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"runisle/internal/guestarchive"
)

func TestArtifactName(t *testing.T) {
	for _, v := range []string{"nul.exe", "COM9.txt", "ab.", "a b", "unsafe\n", "CON", "中文"} {
		if artifactName(v) != "artifact.bin" {
			t.Error(v)
		}
	}
	if artifactName("reports/result-1.txt") != "result-1.txt" {
		t.Fatal("safe name changed")
	}
}

func TestArtifactExpiryFairness(t *testing.T) {
	s, ctx, cmd, p, root := storageFixture(t)
	a := cmd.Actor
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO operations(tenant_id,id,user_id,key_id,project_id,kind,request_id,payload,status)VALUES($1,'op',$2,$3,$4,'sandbox.create','req','{}','succeeded')`, a.TenantID, a.UserID, a.KeyID, p.ID)
	exec(`INSERT INTO runtime_sandboxes(tenant_id,id,project_id,name,runtime_instance_id,provider_kind,provider_identity,template_revision_id,build_ref,build_marker_sha256,incarnation_id,creation_key,active_operation_id,hard_expires_at)
 VALUES($1,'box',$2,'box','host','native_firecracker','identity','rev','build','marker','inc','create','op',now()+interval '1 hour')`, a.TenantID, p.ID)
	cmd.Key = "workspace"
	w, err := s.CreateWorkspace(ctx, cmd, p.ID, *p.RevisionID, "private")
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.CreateUser(ctx, cmd, "Else", "member")
	if err != nil {
		t.Fatal(err)
	}
	data := []byte("sample")
	sha := guestarchive.FileDigest(data)
	add := func(id string) {
		exec(`INSERT INTO sandbox_artifacts(tenant_id,id,project_id,owner_id,sandbox_id,workspace_id,ownership_generation,incarnation_id,filename,size_bytes,digest,ready)
 VALUES($1,$2,$3,$4,'box',$5,1,'inc','out',6,$6,true)`, a.TenantID, id, p.ID, a.UserID, w.ID, sha)
	}
	id := NewID("guest-export")
	add(id)
	if err = s.objects.stage(ctx, a.TenantID, id, ObjectRef{Size: 6, SHA256: sha}, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	name := func(id string) string { return filepath.Join(root, a.TenantID, id) }
	if _, _, err = s.OpenSandboxArtifact(ctx, cmd, id); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE workspaces SET private_owner_id=$2 WHERE tenant_id=$1`, a.TenantID, other.ID)
	if _, _, err = s.OpenSandboxArtifact(ctx, cmd, id); err == nil {
		t.Fatal("private workspace leaked")
	}
	exec(`UPDATE workspaces SET private_owner_id=NULL WHERE tenant_id=$1`, a.TenantID)
	preview, err := s.ProjectDeletionPreview(ctx, a, p.ID)
	if err != nil || !slices.ContainsFunc(preview.Blockers, func(b ProjectBlocker) bool { return b.Kind == "sandbox_artifacts" }) {
		t.Fatal("missing project guard", err)
	}
	bad := []string{}
	for range 32 {
		k := NewID("guest-export")
		add(k)
		bad = append(bad, k)
		if err = os.Mkdir(name(k), 0700); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE sandbox_artifacts SET expires_at=now()-CASE WHEN id=$2 THEN interval '1 minute' ELSE interval '1 day' END WHERE tenant_id=$1`, a.TenantID, id)
	if _, _, err = s.OpenSandboxArtifact(ctx, cmd, id); err == nil {
		t.Fatal("expired artifact visible")
	}
	sweep := func() {
		if err = s.cleanupExpiredGuestTransfers(ctx); err != nil {
			t.Fatal(err)
		}
	}
	check := func(n int) {
		var count, size int
		if err = s.pool.QueryRow(ctx, `SELECT count(*),coalesce(sum(size_bytes),0) FROM sandbox_artifacts WHERE tenant_id=$1`, a.TenantID).Scan(&count, &size); err != nil || count != n || size != 6*n {
			t.Fatal("charge mismatch", count, size, err)
		}
	}
	sweep()
	check(33)
	sweep()
	check(32)
	if _, err = os.Stat(name(id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("file remains")
	}
	for _, k := range bad {
		if err = os.Remove(name(k)); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE sandbox_artifacts SET cleanup_after=now() WHERE tenant_id=$1`, a.TenantID)
	sweep()
	check(0)
}

func TestPostgresArtifactPermanentQuotaAndDelete(t *testing.T) {
	s, ctx, cmd, p, root := storageFixture(t)
	a := cmd.Actor
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := s.pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`INSERT INTO operations(tenant_id,id,user_id,key_id,project_id,kind,request_id,payload,status)VALUES($1,'op',$2,$3,$4,'sandbox.create','req','{}','succeeded')`, a.TenantID, a.UserID, a.KeyID, p.ID)
	exec(`INSERT INTO runtime_sandboxes(tenant_id,id,project_id,name,runtime_instance_id,provider_kind,provider_identity,template_revision_id,build_ref,build_marker_sha256,incarnation_id,creation_key,active_operation_id,hard_expires_at)
 VALUES($1,'box',$2,'box','host','native_firecracker','identity','rev','build','marker','inc','create','op',now()+interval '1 hour')`, a.TenantID, p.ID)
	data := []byte("0123456789")
	digest := guestarchive.FileDigest(data)
	id := NewID("guest-export")
	if err := s.objects.stage(ctx, a.TenantID, id, ObjectRef{Size: int64(len(data)), SHA256: digest}, bytes.NewReader(data)); err != nil {
		t.Fatal(err)
	}
	manifest := []byte(`["` + digest + `"]`)
	exec(`INSERT INTO sandbox_artifacts(tenant_id,id,owner_id,project_id,sandbox_id,workspace_id,ownership_generation,incarnation_id,filename,size_bytes,digest,ready,expires_at,chunk_size,chunk_digests)
 VALUES($1,$2,$3,$4,'box',NULL,1,'inc','result.bin',10,$5,true,NULL,8388608,$6::jsonb)`, a.TenantID, id, a.UserID, p.ID, digest, manifest)
	item, content, err := s.OpenSandboxArtifact(ctx, cmd, id)
	if err != nil || item.Expires != nil || !bytes.Equal(content, data) {
		t.Fatalf("permanent artifact unreadable: %+v %v", item, err)
	}
	usage, err := s.SandboxArtifactUsage(ctx, a)
	if err != nil || usage.UsedBytes != 10 || usage.ReservedBytes != 0 || usage.QuotaBytes != DefaultArtifactQuotaBytes {
		t.Fatalf("usage mismatch: %+v %v", usage, err)
	}
	exec(`UPDATE tenant_memberships SET artifact_quota_bytes=10 WHERE tenant_id=$1 AND user_id=$2`, a.TenantID, a.UserID)
	err = s.transaction(ctx, func(tx pgx.Tx) error { return reserveArtifactBytes(ctx, tx, a.TenantID, a.UserID, 1) })
	var problem *Error
	if !errors.As(err, &problem) || problem.Code != "ARTIFACT_QUOTA_EXCEEDED" {
		t.Fatalf("quota overrun accepted: %v", err)
	}
	if err = s.transaction(ctx, func(tx pgx.Tx) error { return reserveArtifactBytes(ctx, tx, a.TenantID, a.UserID, 0) }); err != nil {
		t.Fatalf("zero-byte reservation at quota rejected: %v", err)
	}
	exec(`UPDATE tenant_memberships SET artifact_quota_bytes=$3 WHERE tenant_id=$1 AND user_id=$2`, a.TenantID, a.UserID, DefaultArtifactQuotaBytes)
	if err = s.cleanupExpiredGuestTransfers(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.pool.QueryRow(ctx, `SELECT count(*) FROM sandbox_artifacts WHERE tenant_id=$1`, a.TenantID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("permanent artifact was swept: %d %v", count, err)
	}
	cmd.Key = "delete-artifact"
	deleted, err := s.DeleteSandboxArtifact(ctx, cmd, id)
	if err != nil || !deleted.Deleted || deleted.ArtifactID != id {
		t.Fatalf("delete failed: %+v %v", deleted, err)
	}
	if replay, err := s.DeleteSandboxArtifact(ctx, cmd, id); err != nil || !replay.Deleted {
		t.Fatalf("delete replay failed: %+v %v", replay, err)
	}
	if _, err := os.Stat(filepath.Join(root, a.TenantID, id)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("artifact object remains: %v", err)
	}
	usage, err = s.SandboxArtifactUsage(ctx, a)
	if err != nil || usage.UsedBytes != 0 {
		t.Fatalf("delete did not release quota: %+v %v", usage, err)
	}
	cmd.Key = "delete-missing"
	if _, err := s.DeleteSandboxArtifact(ctx, cmd, id); err == nil {
		t.Fatal("missing artifact deleted")
	}
}
