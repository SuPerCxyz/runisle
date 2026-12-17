package platform

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
)

// Test-only injection. Both instances have distinct PostgreSQL pools and
// scratch directories. Neither has a path for a persistent object.
func ObjectPeer(t *testing.T, ctx context.Context, origin *Service) (*Service, func(string)) {
	t.Helper()
	peer, err := Open(ctx, os.Getenv("RUNISLE_TEST_DATABASE_URL"), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(peer.Close)
	if err = peer.ConfigureObjects(filepath.Join(t.TempDir(), "scratch")); err != nil {
		t.Fatal(err)
	}
	shared := new(memoryObjects)
	for _, s := range []*Service{origin, peer} {
		local := s.objects.backend.(*localObjects)
		t.Cleanup(func() {
			if err := local.close(); err != nil {
				t.Error(err)
			}
		})
		s.objects = newObjectAccess(shared.client(), local.archiveScratch)
	}
	return peer, func(mode string) { shared.mu.Lock(); defer shared.mu.Unlock(); shared.fail = mode }
}

func TestPostgresObjectPublication(t *testing.T) {
	s, ctx, cmd, p, _ := storageFixture(t)
	peer, fail := ObjectPeer(t, ctx, s)
	tenant := cmd.Actor.TenantID
	for _, mode := range []string{"create", "write", "shortWrite", "writeClose", "stageCorrupt", "publish", "receipt", "finalCorrupt"} {
		body := []byte("reservation " + mode)
		ref := objectTestRef(body)
		cmd.Key = NewID("upload")
		plan, err := s.BeginUpload(ctx, cmd, p.ID, []ObjectRef{ref})
		if err != nil {
			t.Fatal(err)
		}
		fail(mode)
		err = s.PutChunk(ctx, cmd, plan.ID, 0, bytes.NewReader(body))
		fail("")
		if err == nil {
			t.Fatal("failure accepted", mode)
		}
		if current, err := peer.GetUpload(ctx, cmd.Actor, plan.ID); err != nil || current.RequiredUploadBytes != ref.Size {
			t.Fatal("uncommitted bytes reusable", mode, err)
		}
		var published bool
		if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM content_objects WHERE tenant_id=$1 AND digest=$2
        UNION ALL SELECT 1 FROM project_objects WHERE tenant_id=$1 AND digest=$2)`, tenant, ref.SHA256).Scan(&published); err != nil || published {
			t.Fatal("failed transfer published", mode, err)
		}
		if _, err = s.pool.Exec(ctx, `UPDATE object_upload_reservations SET expires_at=clock_timestamp()-interval '1 min' WHERE tenant_id=$1 AND upload_id=$2`, tenant, plan.ID); err != nil {
			t.Fatal(err)
		}
		if err := peer.cleanupExpiredStorage(ctx); err != nil {
			t.Fatal(err)
		}
		if _, ok := s.objects.backend.(*memoryClient).data[objectKey{tenant, ref.SHA256}]; ok {
			t.Fatal("orphan not reclaimed", mode)
		}
		if err := peer.PutChunk(ctx, cmd, plan.ID, 0, bytes.NewReader(body)); err != nil {
			t.Fatal("repair", mode, err)
		}
		if current, err := s.GetUpload(ctx, cmd.Actor, plan.ID); err != nil || current.RequiredUploadBytes != 0 {
			t.Fatal("repair not visible", mode, err)
		}
	}
	for key := range s.objects.backend.(*memoryClient).data {
		if !digestPattern.MatchString(key.name) {
			t.Fatal("leaked staging reservation")
		}
	}
}

func TestObjectLocalHistoricalLayout(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	data := []byte("legacy object")
	ref := objectTestRef(data)
	tenant := "old"
	if err := os.Mkdir(filepath.Join(root, tenant), 0700); err != nil {
		t.Fatal(err)
	}
	oldPath := filepath.Join(root, tenant, ref.SHA256)
	if err := os.WriteFile(oldPath, data, 0600); err != nil {
		t.Fatal(err)
	}
	s := new(Service)
	if err := s.ConfigureObjects(root); err != nil {
		t.Fatal(err)
	}
	defer s.objects.backend.close()
	var raw bytes.Buffer
	if err := s.objects.readFile(ctx, tenant, File{SHA256: ref.SHA256, Size: ref.Size}, &raw); err != nil || !bytes.Equal(raw.Bytes(), data) {
		t.Fatal("legacy object unreadable", err)
	}
	if err := os.Link(oldPath, oldPath+".alias"); err != nil {
		t.Fatal(err)
	}
	if ok, err := s.objects.verified(ctx, tenant, ref); err != nil || ok {
		t.Fatal("linked file accepted")
	}
	if err := s.objects.reclaim(ctx, tenant, ref); !errors.Is(err, errObjectPermissions) {
		t.Fatal("linked file accepted for cleanup", err)
	}
	if err := os.Remove(oldPath + ".alias"); err != nil {
		t.Fatal(err)
	}
	if err := s.objects.reclaim(ctx, tenant, ref); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(oldPath); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("cleanup failed")
	}
}
