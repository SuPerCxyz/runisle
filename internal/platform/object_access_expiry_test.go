package platform

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"testing"
	"time"

	"runisle/internal/runtime"
)

type objectExportFixture struct{ workspaceGuestFixture }

func (g *objectExportFixture) ReadFile(ctx context.Context, ref runtime.Ref, path string, start, limit int) (runtime.GuestFile, error) {
	data := []byte("a file from the guest")
	if _, err := g.Get(ctx, ref); err != nil {
		return runtime.GuestFile{}, err
	}
	if start != 0 || limit < len(data) {
		return runtime.GuestFile{}, Unsupported("fixture range")
	}
	return runtime.GuestFile{Path: path, Content: data, Size: int64(len(data)), SHA256: objectTestRef(data).SHA256}, nil
}
func (*objectExportFixture) WriteFile(context.Context, runtime.Ref, string, string, *string, []byte) (runtime.GuestFile, error) {
	return runtime.GuestFile{}, Unsupported("read-only fixture")
}

type waitObjectRead struct {
	objectBackend
	onOpen func()
}

func (w *waitObjectRead) open(ctx context.Context, k objectKey, ref ObjectRef) (io.ReadCloser, error) {
	src, err := w.objectBackend.open(ctx, k, ref)
	if err == nil && w.onOpen != nil {
		hook := w.onOpen
		w.onOpen = nil
		hook()
	}
	return src, err
}

func TestPostgresObjectReadExpiry(t *testing.T) {
	s, ctx, owner, pr, _ := storageFixture(t)
	guest := new(objectExportFixture)
	if err := s.ConfigureRuntime(ctx, RuntimeBinding{TenantID: owner.Actor.TenantID, InstanceID: "export-guest", TemplateRevisionID: "test-export",
		BuildRef: "sha256:" + strings.Repeat("b", 64), BuildMarkerSHA256: strings.Repeat("a", 64), Provider: guest}); err != nil {
		t.Fatal(err)
	}
	owner.Key = NewID("launch")
	op, err := s.CreateSandbox(ctx, owner, CreateSandbox{ProjectID: pr.ID, TemplateID: "test-export"})
	if err != nil || op.ResourceID == nil {
		t.Fatal("launch", err)
	}
	sandbox := *op.ResourceID
	worker, err := s.claimOperation(ctx, "export-worker", time.Minute)
	if err != nil || worker == nil || worker.ID != op.ID {
		t.Fatal("claim", err)
	}
	if err := s.processOperation(ctx, worker); err != nil {
		t.Fatal(err)
	}

	gate := &waitObjectRead{objectBackend: s.objects.backend}
	s.objects.backend = gate
	makeKey := func() Command {
		t.Helper()
		owner.Key = NewID("issue")
		_, token, err := s.IssueKey(ctx, owner, owner.Actor.UserID, "short key", time.Now().Add(time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		actor, err := s.Authenticate(ctx, token)
		if err != nil {
			t.Fatal(err)
		}
		return Command{Actor: actor, Key: NewID("short"), RequestID: NewID("request")}
	}
	expireDuringRead := func(cmd Command) {
		t.Helper()
		var until time.Time
		err := s.pool.QueryRow(ctx, `UPDATE api_keys SET expires_at=clock_timestamp()+interval '0.5 seconds' WHERE tenant_id=$1 AND id=$2 RETURNING expires_at`, cmd.Actor.TenantID, cmd.Actor.KeyID).Scan(&until)
		if err != nil {
			t.Fatal(err)
		}
		gate.onOpen = func() {
			// PostgreSQL clock also controls the key's time of expiration.
			_, err := s.pool.Exec(ctx, `SELECT pg_sleep(GREATEST(0,extract(epoch FROM $1::timestamptz-clock_timestamp())+0.01))`, until)
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	denied := func(step string, err error) {
		t.Helper()
		var reason *Error
		if gate.onOpen != nil || !errors.As(err, &reason) || reason.Code != "AUTH_REQUIRED" {
			t.Fatalf("%s did not reject expired key after I/O: %v", step, err)
		}
	}
	stage := makeKey()
	expireDuringRead(stage)
	artifact, err := s.DownloadSandboxFile(ctx, stage, sandbox, "hello", 1024)
	denied("publishing", err)
	var ready bool
	if err = s.pool.QueryRow(ctx, `SELECT ready FROM runtime_file_exports WHERE tenant_id=$1 AND key_id=$2`, stage.Actor.TenantID, stage.Actor.KeyID).Scan(&ready); err != nil || ready || artifact.ID != "" {
		t.Fatal("expired publication", err)
	}
	for _, reuse := range []bool{false, true} {
		reader := makeKey()
		saved, err := s.DownloadSandboxFile(ctx, reader, sandbox, "hello", 1024)
		if err != nil {
			t.Fatal("authorized export", err)
		}
		expireDuringRead(reader)
		if reuse {
			stale, err := s.DownloadSandboxFile(ctx, reader, sandbox, "hello", 1024)
			denied("export reuse", err)
			if stale.ID != "" {
				t.Fatal("expired receipt exposed")
			}
		} else {
			content, err := s.OpenSandboxFile(ctx, reader, sandbox, saved.ID, 1024)
			denied("export read", err)
			if len(content) != 0 {
				t.Fatal("expired read returned bytes")
			}
		}
	}

	reader := makeKey()
	content := []byte("private upload")
	ref := objectTestRef(content)
	upload, err := s.BeginUpload(ctx, reader, pr.ID, []ObjectRef{ref})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.PutChunk(ctx, reader, upload.ID, 0, bytes.NewReader(content)); err != nil {
		t.Fatal(err)
	}
	expireDuringRead(reader)
	status, err := s.GetUpload(ctx, reader.Actor, upload.ID)
	denied("chunk metadata", err)
	if status.ID != "" {
		t.Fatal("expired upload leaked metadata")
	}
}

type badObjectEnd struct{}

func (badObjectEnd) Read([]byte) (int, error) { return 0, errors.Join(io.EOF, errMemoryObject) }

func TestObjectReadCompositeEOF(t *testing.T) {
	data := []byte("known length")
	src := io.MultiReader(bytes.NewReader(data), badObjectEnd{})
	if err := copyObject(t.Context(), objectTestRef(data), src, io.Discard); !errors.Is(err, errMemoryObject) {
		t.Fatal("trailer failure hidden", err)
	}
}
