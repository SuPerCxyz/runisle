package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"runisle/internal/guestarchive"
	"runisle/internal/runtime"
)

type workspaceGuestFixture struct {
	runtime.Provider
	root        *os.Root
	instance    runtime.Instance
	afterImport func(guestarchive.Receipt)
}

func (*workspaceGuestFixture) Kind() string                      { return runtime.NativeKind }
func (*workspaceGuestFixture) Fingerprint() string               { return "runtime-workspace-fixture" }
func (*workspaceGuestFixture) VerifyScope(context.Context) error { return nil }
func (f *workspaceGuestFixture) Create(_ context.Context, req runtime.CreateRequest) (runtime.Instance, error) {
	f.instance = runtime.Instance{ID: req.CreationKey, State: "running", EndAt: time.Now().Add(req.Timeout)}
	return f.instance, nil
}
func (f *workspaceGuestFixture) Get(_ context.Context, ref runtime.Ref) (runtime.Instance, error) {
	if f.instance.ID != ref.ID || ref.ID != ref.CreationKey {
		return runtime.Instance{}, errors.New("instance mismatch")
	}
	return f.instance, nil
}
func (f *workspaceGuestFixture) Probe(_ context.Context, ref runtime.Ref, marker string) (runtime.Readiness, error) {
	valid := ref.ID == f.instance.ID && marker == strings.Repeat("a", 64)
	return runtime.Readiness{BuildVerified: valid, GuestAgentReady: valid}, nil
}
func (f *workspaceGuestFixture) Kill(_ context.Context, ref runtime.Ref) error {
	if ref.ID != f.instance.ID {
		return errors.New("instance mismatch")
	}
	f.instance.State = "stopped"
	return nil
}
func (f *workspaceGuestFixture) Exec(_ context.Context, ref runtime.Ref, cmd runtime.Command) (runtime.Exit, error) {
	if ref.ID != f.instance.ID || len(cmd.Args) != 1 {
		return runtime.Exit{}, errors.New("unexpected execution")
	}
	file, err := f.root.ReadFile(cmd.Args[0])
	return runtime.Exit{Stdout: string(file), PID: 1}, err
}
func (f *workspaceGuestFixture) ImportWorkspace(ctx context.Context, ref runtime.Ref, spec guestarchive.Receipt, archive io.Reader) (guestarchive.Receipt, error) {
	if ref.ID != f.instance.ID {
		return guestarchive.Receipt{}, errors.New("instance mismatch")
	}
	if err := guestarchive.Import(ctx, f.root, spec, archive, -1, -1); err != nil {
		return guestarchive.Receipt{}, err
	}
	f.afterImport(spec)
	return spec, nil
}

func TestSandboxWorkspaceMaterialization(t *testing.T) {
	for _, changedLease := range []bool{false, true} {
		t.Run(fmt.Sprintf("lease_changed_%t", changedLease), func(t *testing.T) {
			s, ctx, cmd, project, _ := storageFixture(t)
			cmd.Key = "create-workspace"
			workspace, err := s.CreateWorkspace(ctx, cmd, project.ID, *project.RevisionID, "immutable source")
			if err != nil {
				t.Fatal(err)
			}
			const data = "restored checkpoint bytes\n"
			const filename = "nested/file.txt"
			object := ObjectRef{SHA256: fmt.Sprintf("%x", sha256.Sum256([]byte(data))), Size: int64(len(data))}
			cmd.Key = "upload"
			upload, err := s.BeginUpload(ctx, cmd, project.ID, []ObjectRef{object})
			if err != nil {
				t.Fatal(err)
			}
			if err := s.PutChunk(ctx, cmd, upload.ID, 0, strings.NewReader(data)); err != nil {
				t.Fatal(err)
			}
			cmd.Key = "edit-lease"
			lease, err := s.AcquireWorkspaceLease(ctx, cmd, workspace.ID, 60, nil)
			if err != nil {
				t.Fatal(err)
			}
			fence := WriteFence{LeaseID: lease.ID, Epoch: lease.Epoch}
			cmd.Key = "edit"
			workspace, err = s.EditWorkspace(ctx, cmd, workspace.ID, WorkspaceEdit{WriteFence: fence, ExpectedGeneration: workspace.CurrentGeneration,
				Changes: []FileChange{{Path: filename, File: &File{SHA256: object.SHA256, Size: object.Size, Mode: 0640}}}})
			if err != nil {
				t.Fatal(err)
			}
			cmd.Key = "release-edit"
			workspace, err = s.ReleaseWorkspaceLease(ctx, cmd, workspace.ID, fence)
			if err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			var transferred guestarchive.Receipt
			guest := &workspaceGuestFixture{root: root, afterImport: func(receipt guestarchive.Receipt) {
				transferred = receipt
				if changedLease {
					if _, err := s.pool.Exec(ctx, `UPDATE workspaces SET writer_epoch=writer_epoch+1,writer_lease_id='replacement' WHERE tenant_id=$1 AND id=$2`, cmd.Actor.TenantID, workspace.ID); err != nil {
						t.Fatal(err)
					}
				}
			}}
			if err := s.ConfigureRuntime(ctx, RuntimeBinding{TenantID: cmd.Actor.TenantID, InstanceID: "fixture-runtime", TemplateRevisionID: "fixture-template",
				BuildRef: "sha256:" + strings.Repeat("c", 64), BuildMarkerSHA256: strings.Repeat("a", 64), Provider: guest}); err != nil {
				t.Fatal(err)
			}
			launch := CreateSandbox{ProjectID: project.ID, TemplateID: "fixture-template", WorkspaceIDs: []string{workspace.ID}}
			cmd.Key = "launch"
			created, err := s.CreateSandbox(ctx, cmd, launch)
			if err != nil {
				t.Fatal(err)
			}
			if created.ResourceID == nil {
				t.Fatal("sandbox operation lacks its resource ID")
			}
			id := *created.ResourceID
			if pending, err := s.GetSandboxReadiness(ctx, cmd.Actor, id); err != nil || pending.WorkspaceReady {
				t.Fatalf("unverified workspace reported ready: %+v %v", pending, err)
			}
			cmd.Key = "second-launch"
			var problem *Error
			if _, err := s.CreateSandbox(ctx, cmd, launch); !errors.As(err, &problem) || problem.Code != "WORKSPACE_BUSY" {
				t.Fatalf("second writer was allowed: %v", err)
			}
			process := func(id string) {
				t.Helper()
				job, err := s.claimOperation(ctx, "workspace-worker", time.Minute)
				if err != nil || job == nil || job.ID != id {
					t.Fatalf("claim: %v", err)
				}
				if err := s.processOperation(ctx, job); err != nil {
					t.Fatal(err)
				}
			}
			process(created.ID)
			ready, err := s.GetSandboxReadiness(ctx, cmd.Actor, id)
			if err != nil || ready.WorkspaceReady == changedLease || transferred.WorkspaceID != workspace.ID || transferred.Generation != int64(workspace.CurrentGeneration) ||
				transferred.LeaseEpoch <= lease.Epoch || transferred.IncarnationID != ready.IncarnationID {
				t.Fatalf("unexpected materialization: %+v, %+v, %v", ready, transferred, err)
			}
			completed, err := s.GetOperation(ctx, cmd.Actor, created.ID)
			if err != nil {
				t.Fatal(err)
			}
			cmd.Key = "run"
			command := GuestAction{Executable: "/bin/cat", Args: []string{filename}, WorkingDir: "/workspace", TimeoutSeconds: 3}
			executed, err := s.QueueExecution(ctx, cmd, id, command)
			if changedLease {
				if completed.State != "failed" || !errors.As(err, &problem) || problem.Code != "WORKSPACE_NOT_READY" {
					t.Fatalf("stale receipt was published: %+v %v", completed, err)
				}
				return
			}
			if err != nil || completed.State != "succeeded" {
				t.Fatalf("verified workspace unusable: %+v %v", completed, err)
			}
			process(executed.ID)
			read, err := s.GetExecution(ctx, cmd.Actor, *executed.ResourceID)
			if err != nil || read.Stdout != data {
				t.Fatalf("Guest did not read the checkpoint: %+v %v", read, err)
			}
			cmd.Key = "kill"
			kill, err := s.SandboxAction(ctx, cmd, id, "kill", nil)
			if err != nil {
				t.Fatal(err)
			}
			process(kill.ID)
			retained, err := s.GetWorkspace(ctx, cmd.Actor, workspace.ID)
			if err != nil || retained.WriterID != nil || retained.LastCheckpointID == nil {
				t.Fatalf("runtime cleanup affected checkpoint or lease: %+v %v", retained, err)
			}
		})
	}
}
