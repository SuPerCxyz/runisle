package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

func storageFixture(t *testing.T) (*Service, context.Context, Command, Project, string) {
	t.Helper()
	s, ctx := integrationService(t)
	root := filepath.Join(t.TempDir(), "objects")
	if err := s.ConfigureObjects(root); err != nil {
		t.Fatal(err)
	}
	actor, _, err := s.Bootstrap(ctx, NewID("storage"), "Storage", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	cmd := Command{Actor: actor, RequestID: NewID("req"), Key: "create"}
	p, err := s.CreateProject(ctx, cmd, CreateProject{Name: "Workspace"})
	if err != nil {
		t.Fatal(err)
	}
	return s, ctx, cmd, p, root
}

func TestCheckpointFinalFenceRollback(t *testing.T) {
	s, ctx, cmd, p, _ := storageFixture(t)
	cmd.Key = "workspace"
	w, err := s.CreateWorkspace(ctx, cmd, p.ID, *p.RevisionID, "ws")
	if err != nil {
		t.Fatal(err)
	}
	cmd.Key = "lease"
	lease, err := s.AcquireWorkspaceLease(ctx, cmd, w.ID, 600, nil)
	if err != nil {
		t.Fatal(err)
	}
	writer := &WriteFence{LeaseID: lease.ID, Epoch: lease.Epoch}
	for _, update := range []string{
		`UPDATE workspaces SET writer_expires_at=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2`,
		`UPDATE workspaces SET writer_epoch=writer_epoch+1 WHERE tenant_id=$1 AND id=$2`,
		`UPDATE workspaces SET generation=generation+1 WHERE tenant_id=$1 AND id=$2`,
	} {
		err := s.transaction(ctx, func(tx pgx.Tx) error {
			before, err := readWorkspace(ctx, tx, cmd.Actor, w.ID, true)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, update, cmd.Actor.TenantID, w.ID); err != nil {
				return err
			}
			_, err = saveCheckpoint(ctx, tx, cmd.Actor, before, writer)
			return err
		})
		var problem *Error
		if !errors.As(err, &problem) || problem.Code != "WORKSPACE_BUSY" {
			t.Fatalf("stale checkpoint publication did not conflict: %v", err)
		}
	}
	var history int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM workspace_checkpoints WHERE tenant_id=$1 AND workspace_id=$2`, cmd.Actor.TenantID, w.ID).Scan(&history); err != nil || history != 0 {
		t.Fatalf("failed checkpoint left unpublished rows: count=%d err=%v", history, err)
	}
	cmd.Key = "save-after-conflicts"
	if _, err := s.CheckpointWorkspace(ctx, cmd, w.ID, "host_local", lease.Version, writer); err != nil {
		t.Fatal(err)
	}
}

func TestExpiredUploadReservationReclaimsOnlyOrphans(t *testing.T) {
	s, ctx, cmd, p, root := storageFixture(t)
	a, b := "published data", "unpublished data"
	ref := func(data string) ObjectRef {
		digest := sha256.Sum256([]byte(data))
		return ObjectRef{SHA256: hex.EncodeToString(digest[:]), Size: int64(len(data))}
	}
	committed, orphan := ref(a), ref(b)
	cmd.Key = "upload"
	upload, err := s.BeginUpload(ctx, cmd, p.ID, []ObjectRef{committed, orphan})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.PutChunk(ctx, cmd, upload.ID, 0, strings.NewReader(a)); err != nil {
		t.Fatal(err)
	}
	_, staging, err := s.reserveChunk(ctx, cmd, upload.ID, 1, s.objects)
	if err != nil || staging == "" {
		t.Fatalf("reserve interrupted object: %v", err)
	}
	if err := s.objects.stage(ctx, cmd.Actor.TenantID, staging, orphan, strings.NewReader(b)); err != nil {
		t.Fatal(err)
	}
	if err := s.objects.publishObject(ctx, cmd.Actor.TenantID, staging, orphan); err != nil {
		t.Fatal(err)
	}
	// The stored bytes reached their final path, but the corresponding SQL transaction never committed.
	if _, err := s.pool.Exec(ctx, `UPDATE object_upload_reservations SET expires_at=clock_timestamp()-interval '1 second'
		WHERE tenant_id=$1 AND id=$2`, cmd.Actor.TenantID, staging); err != nil {
		t.Fatal(err)
	}
	if err := s.cleanupExpiredStorage(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, cmd.Actor.TenantID, orphan.SHA256)); !os.IsNotExist(err) {
		t.Fatal("expired uncommitted content was retained")
	}
	var active int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM object_upload_reservations WHERE tenant_id=$1`, cmd.Actor.TenantID).Scan(&active); err != nil || active != 0 {
		t.Fatalf("expired reservation was not released: count=%d err=%v", active, err)
	}
	if health, err := s.objects.verified(ctx, cmd.Actor.TenantID, committed); err != nil || !health {
		t.Fatalf("expiry cleanup affected committed objects: %v", err)
	}
	if err := s.PutChunk(ctx, cmd, upload.ID, 1, strings.NewReader(b)); err != nil {
		t.Fatalf("retry could not publish the orphan's validated input: %v", err)
	}
}
