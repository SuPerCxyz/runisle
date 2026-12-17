package platform

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"runisle/internal/runtime"
)

type buildProvider struct {
	workspaceGuestFixture
	launches   int
	fail       bool
	verify     func()
	refuseKill bool
}

func (*buildProvider) Kind() string { return runtime.E2BKind }
func (*buildProvider) MatchesWorkspaceImage(value string) bool {
	return value == strings.Repeat("a", 64)
}
func (p *buildProvider) Create(ctx context.Context, req runtime.CreateRequest) (runtime.Instance, error) {
	if req.BuildRef != "target:12345678-1234-1234-1234-123456789abc" {
		return runtime.Instance{}, errors.New("wrong build")
	}
	p.launches++
	_, _ = p.workspaceGuestFixture.Create(ctx, req)
	p.instance.CPUCount, p.instance.MemoryMB, p.instance.EnvdVersion = 2, 512, "v0.10.0"
	return p.instance, nil
}
func (p *buildProvider) Probe(context.Context, runtime.Ref, string) (runtime.Readiness, error) {
	if p.verify != nil {
		p.verify()
	}
	return runtime.Readiness{GuestAgentReady: true, BuildVerified: !p.fail}, nil
}
func (p *buildProvider) Exec(_ context.Context, _ runtime.Ref, c runtime.Command) (runtime.Exit, error) {
	switch c.Executable {
	case "/usr/bin/uname":
		return runtime.Exit{Stdout: "x86_64"}, nil
	case "/usr/bin/which":
		if len(c.Args) == 1 && c.Args[0] == "python3" {
			return runtime.Exit{Stdout: "/usr/bin/python3"}, nil
		}
	case "/usr/bin/python3":
		return runtime.Exit{Stdout: "Python 3.11.12"}, nil
	}
	return runtime.Exit{Code: 127}, nil
}
func (p *buildProvider) Kill(ctx context.Context, ref runtime.Ref) error {
	if p.refuseKill {
		return errors.New("provider unavailable")
	}
	return p.workspaceGuestFixture.Kill(ctx, ref)
}
func (p *buildProvider) ConfirmSandboxAbsent(_ context.Context, ref runtime.Ref) (bool, error) {
	return p.instance.ID == ref.ID && p.instance.State == "stopped", nil
}

func buildFixture(t *testing.T, s *Service, ctx context.Context) (Actor, *buildProvider, ImageBuilder, *atomic.Int32) {
	t.Helper()
	owner, _, err := s.Bootstrap(ctx, NewID("image"), "Image builder", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	r := ImageRecipe{ID: "helper", Tenant: owner.TenantID, Runtime: "provider", Kind: runtime.E2BKind, License: "Apache-2.0",
		Guest: strings.Repeat("a", 64), Builder: strings.Repeat("b", 64), BaseTemplate: "base", BaseBuild: "base:12345678-1234-1234-1234-123456789abc"}
	slot := ImageBuilder{Recipe: r, Socket: filepath.Join(t.TempDir(), "rpc"), digest: r.hash()}
	listener, err := net.Listen("unix", slot.Socket)
	if err != nil {
		t.Fatal(err)
	}
	var status atomic.Int32
	deferClose := make(chan struct{})
	go func() {
		defer close(deferClose)
		for {
			c, err := listener.Accept()
			if err != nil {
				return
			}
			_ = c.SetDeadline(time.Now().Add(2 * time.Second))
			var req map[string]string
			if json.NewDecoder(c).Decode(&req) == nil {
				reply := imageReceipt{State: "ready", ID: req["image_build_id"], Digest: req["recipe_sha256"]}
				if req["action"] == "cancel" {
					reply.State = "cancelled"
					if status.Load() == 5 {
						reply.State = "unknown"
					}
				}
				if req["action"] == "build" {
					reply.State = []string{"complete", "interrupted", "failed", "timed_out", "building", "unknown"}[status.Load()]
					reply.BuildRef = "target:12345678-1234-1234-1234-123456789abc"
					reply.Marker = r.marker()
				}
				_ = json.NewEncoder(c).Encode(reply)
			}
			c.Close()
		}
	}()
	t.Cleanup(func() { listener.Close(); <-deferClose })
	provider := new(buildProvider)
	if err := s.ConfigureRuntime(ctx, RuntimeBinding{TenantID: r.Tenant, InstanceID: r.Runtime, TemplateRevisionID: r.BaseTemplate, BuildRef: r.BaseBuild, BuildMarkerSHA256: strings.Repeat("a", 64), Provider: provider}); err != nil {
		t.Fatal(err)
	}
	if err := s.ConfigureImageBuilders(ctx, []ImageBuilder{slot}); err != nil {
		t.Fatal(err)
	}
	return owner, provider, slot, &status
}

func imageArgs(slot ImageBuilder) environmentArgs {
	return environmentArgs{"name": "Pinned helper", "runtime_instance_id": slot.Recipe.Runtime, "recipe_artifact_id": slot.Recipe.ID, "recipe_sha256": slot.digest}
}

func testBuildJob(t *testing.T, ctx context.Context, s *Service, owner Actor, b ImageBuild) *claim {
	t.Helper()
	job, err := s.claimOperationKind(ctx, "image-test", operationLease, imageBuildOperation)
	if err != nil || job == nil || job.ID != b.Operation || job.Command.Actor.TenantID != owner.TenantID {
		t.Fatalf("claim failed: %+v %v", job, err)
	}
	return job
}

func TestPostgresImageBuildVerificationAndRelease(t *testing.T) {
	s, ctx := integrationService(t)
	owner, p, slot, _ := buildFixture(t, s, ctx)
	args := imageArgs(slot)
	cmd := Command{Actor: owner, Key: "same", RequestID: NewID("req")}
	start := func() ImageBuild {
		t.Helper()
		b, err := s.startImageBuild(ctx, cmd, args)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := start()
	if start().ID != b.ID || b.State != "queued" {
		t.Fatal("idempotency failed")
	}
	cmd.Key = "reuse"
	if start().ID != b.ID {
		t.Fatal("duplicate active build")
	}
	job := testBuildJob(t, ctx, s, owner, b)
	if err := s.processImageBuild(ctx, job); err != nil {
		t.Fatal(err)
	}
	complete, err := s.GetImageBuild(ctx, owner, b.ID)
	if err != nil || complete.State != "succeeded" || complete.Revision == nil || len(complete.Evidence) != 1 || p.instance.State != "stopped" {
		t.Fatalf("missing evidence: %+v %s %v", complete, valueOrEmpty(complete.Error), err)
	}
	image, err := readEnvironmentImage(ctx, s.pool, owner, "", *complete.Revision)
	if err != nil || image.Status != "quarantined" || image.RevisionData.VerificationState != "verified" || !image.e2bDefaultCompute().satisfies(2, 512) {
		t.Fatalf("candidate: %+v %v", image, err)
	}
	artifact, err := s.GetImageBuildArtifact(ctx, owner, b.ID, complete.Evidence[0])
	if err != nil || artifact.Verification == nil || len(artifact.Verification.Tools) != 1 || artifact.Verification.Tools[0].Version != "3.11.12" || !artifact.Verification.Tools[0].Default {
		t.Fatalf("missing verification artifact: %+v %v", artifact, err)
	}
	evidence, err := s.GetEnvironmentEvidence(ctx, owner, complete.Evidence[0])
	if err != nil || evidence["image_build_id"] != b.ID || evidence["sandbox_id"] != nil {
		t.Fatalf("missing image evidence: %v", err)
	}
	if infos := s.RuntimeInfos(owner); len(infos) != 1 || infos[0]["template_revision_id"] != "base" {
		t.Fatal("candidate replaced the default runtime")
	}
	events, err := s.GetImageBuildArtifact(ctx, owner, b.ID, complete.Logs[0])
	if err != nil || len(events.Events) != 4 {
		t.Fatalf("missing logs: %+v %v", events, err)
	}
	if _, err := s.GetImageBuildArtifact(ctx, owner, b.ID, NewID("private")); !sessionNotFound(err) {
		t.Fatal("wrong artifact accepted")
	}
	if _, err := s.GetImageBuildArtifact(ctx, owner, "missing", complete.Logs[0]); !sessionNotFound(err) {
		t.Fatal("wrong build accepted")
	}
	cmd.Key = "create"
	project, err := s.CreateProject(ctx, cmd, CreateProject{Name: "Consumer"})
	if err != nil {
		t.Fatal(err)
	}
	create := CreateSandbox{ProjectID: project.ID, TemplateID: image.Revision}
	cmd.Key = "pre-publish"
	if _, err := s.CreateSandbox(ctx, cmd, create); err == nil {
		t.Fatal("unpublished image was allocated")
	}
	cmd.Key = "publish"
	publish := environmentArgs{"image_id": image.ID, "catalog_status": "enabled", "expected_version": image.Version, "reason": "tested"}
	saved := s.runtimes
	s.runtimes = s.runtimes[:1]
	if _, err := s.setEnvironmentImageStatus(ctx, cmd, publish); err == nil {
		t.Fatal("unbound template was published")
	}
	if err := s.refreshImageBuilds(ctx); err != nil || len(s.runtimes) != len(saved) {
		t.Fatalf("restored binding: %v", err)
	}
	enabled, err := s.setEnvironmentImageStatus(ctx, cmd, publish)
	if err != nil || enabled.Status != "enabled" {
		t.Fatalf("publish: %v", err)
	}
	cmd.Key = "reused"
	if start().ID != b.ID || p.launches != 1 {
		t.Fatal("repeated fixed recipe launched a second probe")
	}
	cmd.Key = "after-publish"
	op, err := s.CreateSandbox(ctx, cmd, create)
	if err != nil {
		t.Fatal(err)
	}
	var actual string
	if err := s.pool.QueryRow(ctx, "SELECT build_ref FROM runtime_sandboxes WHERE tenant_id=$1 AND id=$2", owner.TenantID, op.ResourceID).Scan(&actual); err != nil || actual != artifact.Verification.Build {
		t.Fatalf("build selection: %q %v", actual, err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE environment_image_probes SET observed_at=now()-interval '2 days',expires_at=now()-interval '1 day' WHERE tenant_id=$1 AND image_build_id=$2", owner.TenantID, b.ID); err != nil {
		t.Fatal(err)
	}
	cmd.Key = "expired"
	var stale *Error
	if _, err := s.CreateSandbox(ctx, cmd, create); !errors.As(err, &stale) || stale.Code != "IMAGE_UNVERIFIED" {
		t.Fatalf("expired probe allocated: %v", err)
	}
	cmd.Key = "retire"
	publish["catalog_status"], publish["expected_version"] = "deprecated", enabled.Version
	if _, err := s.setEnvironmentImageStatus(ctx, cmd, publish); err != nil {
		t.Fatal(err)
	}
	cmd.Key = "retired"
	if _, err := s.CreateSandbox(ctx, cmd, create); err == nil {
		t.Fatal("retired image was allocated")
	}
	if _, err := s.startImageBuild(ctx, cmd, args); err == nil {
		t.Fatal("retired evidence was reused")
	}
}

func TestPostgresImageBuildFailures(t *testing.T) {
	s, ctx := integrationService(t)
	owner, p, slot, status := buildFixture(t, s, ctx)
	cmd := Command{Actor: owner, RequestID: NewID("req")}
	run := func(code string, change func(ImageBuild)) {
		t.Helper()
		cmd.Key = NewID("issue")
		b, err := s.startImageBuild(ctx, cmd, imageArgs(slot))
		if err != nil {
			t.Fatal(err)
		}
		job := testBuildJob(t, ctx, s, owner, b)
		if change != nil {
			change(b)
		}
		if err := s.processImageBuild(ctx, job); err != nil {
			t.Fatal(err)
		}
		failed, err := s.GetImageBuild(ctx, owner, b.ID)
		if err != nil || failed.State != "failed" || valueOrEmpty(failed.Error) != code || failed.Revision != nil || len(failed.Evidence) != 0 {
			t.Fatalf("expected %s got %s state=%s err=%v", code, valueOrEmpty(failed.Error), failed.State, err)
		}
	}
	for i, code := range []string{"BUILD_INTERRUPTED", "BUILD_FAILED", "BUILD_TIMEOUT"} {
		status.Store(int32(i + 1))
		run(code, nil)
	}
	status.Store(0)
	run("BUILD_TIMEOUT", func(b ImageBuild) {
		if _, err := s.pool.Exec(ctx, "UPDATE image_builds SET created_at=now()-interval '20 minutes' WHERE tenant_id=$1 AND id=$2", owner.TenantID, b.ID); err != nil {
			t.Fatal(err)
		}
	})
	p.fail = true
	run("BUILD_PROBE_FAILED", nil)
	if p.instance.State != "stopped" || p.launches != 1 {
		t.Fatal("failed verification left a guest running")
	}
	p.fail = false
	key, token, err := s.IssueKey(ctx, cmd, owner.UserID, "temporary", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	cmd.Actor, err = s.Authenticate(ctx, token)
	if err != nil {
		t.Fatal(err)
	}
	p.verify = func() {
		operator := Command{Actor: owner, RequestID: NewID("req"), Key: NewID("revoke")}
		if _, err := s.RevokeKey(ctx, operator, key.ID); err != nil {
			t.Fatal(err)
		}
	}
	run("FORBIDDEN", nil)
	if p.instance.State != "stopped" || p.launches != 2 {
		t.Fatal("revoked verification left a guest running")
	}
	if _, err := s.ListImageRecipes(ctx, cmd.Actor); err == nil {
		t.Fatal("revoked actor read recipe")
	}
	var count int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM environment_images WHERE tenant_id=$1", owner.TenantID).Scan(&count); err != nil || count != 1 {
		t.Fatalf("failed verification published image: %d %v", count, err)
	}
}

func TestPostgresImageBuildReclaim(t *testing.T) {
	s, ctx := integrationService(t)
	owner, p, slot, _ := buildFixture(t, s, ctx)
	cmd := Command{Actor: owner, Key: "reclaim", RequestID: NewID("req")}
	b, err := s.startImageBuild(ctx, cmd, imageArgs(slot))
	if err != nil {
		t.Fatal(err)
	}
	old := testBuildJob(t, ctx, s, owner, b)
	receipt := imageReceipt{State: "complete", ID: b.ID, Digest: slot.digest, BuildRef: "target:12345678-1234-1234-1234-123456789abc", Marker: slot.Recipe.marker()}
	guest, err := p.Create(ctx, runtime.CreateRequest{BuildRef: receipt.BuildRef, CreationKey: imageGuestKey(b.ID)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE image_builds SET candidate=$3,verification_guest_id=$4,state='validating' WHERE tenant_id=$1 AND id=$2", owner.TenantID, b.ID, receipt, guest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(ctx, "UPDATE operations SET lease_until=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2", owner.TenantID, b.Operation); err != nil {
		t.Fatal(err)
	}
	fresh := testBuildJob(t, ctx, s, owner, b)
	if err := s.processImageBuild(ctx, old); !errors.Is(err, errLeaseLost) {
		t.Fatal("stale worker was not fenced")
	}
	if err := s.processImageBuild(ctx, fresh); err != nil {
		t.Fatal(err)
	}
	end, err := s.GetImageBuild(ctx, owner, b.ID)
	if err != nil || valueOrEmpty(end.Error) != "BUILD_INTERRUPTED" || p.instance.State != "stopped" || p.launches != 1 {
		t.Fatalf("reclaim state=%s error=%s launches=%d", end.State, valueOrEmpty(end.Error), p.launches)
	}
}

func TestPostgresImageBuildSlotOwnershipAndRunningCancel(t *testing.T) {
	s, ctx := integrationService(t)
	owner, p, slot, status := buildFixture(t, s, ctx)
	status.Store(4)
	cmd := Command{Actor: owner, Key: "start", RequestID: NewID("req")}
	b, err := s.startImageBuild(ctx, cmd, imageArgs(slot))
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []func(*ImageBuilder){
		func(other *ImageBuilder) { other.Recipe.ID = "another" },
		func(other *ImageBuilder) { other.digest = strings.Repeat("d", 64) },
		func(other *ImageBuilder) { other.Recipe.Tenant = "other" },
	} {
		wrong := slot
		change(&wrong)
		s.imageBuilders = []ImageBuilder{wrong}
		if job, err := s.claimOperationKind(ctx, "wrong", operationLease, imageBuildOperation); err != nil || job != nil {
			t.Fatalf("wrong worker claimed a job %+v %v", job, err)
		}
	}
	s.imageBuilders = []ImageBuilder{slot}
	job := testBuildJob(t, ctx, s, owner, b)
	done := make(chan error, 1)
	run, stop := context.WithCancel(ctx)
	defer stop()
	go func() { done <- s.processImageBuild(run, job) }()
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	timeout := time.After(6 * time.Second)
	for {
		select {
		case err := <-done:
			t.Fatalf("exited before cancellation: %v", err)
		case <-timeout:
			t.Fatal("compiler did not start")
		case <-ticker.C:
		}
		state, err := s.GetImageBuild(ctx, owner, b.ID)
		if err != nil {
			t.Fatal(err)
		}
		if state.State == "building" {
			break
		}
	}
	cmd.Key = "cancel-running"
	cancelled, err := s.ChangeOperation(ctx, cmd, b.Operation, nil, false)
	if err != nil || cancelled.State != "cancel_requested" {
		t.Fatalf("running cancel %+v %v", cancelled, err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-timeout:
		t.Fatal("worker did not observe cancellation")
	}
	final, err := s.GetImageBuild(ctx, owner, b.ID)
	if err != nil || final.State != "cancelled" || p.launches != 0 {
		t.Fatalf("cancelled build: %+v %v", final, err)
	}
	// A fresh key retries a cancelled build without overwriting it.
	cmd.Key = "retry"
	status.Store(0)
	retry, err := s.startImageBuild(ctx, cmd, imageArgs(slot))
	if err != nil || retry.ID == b.ID {
		t.Fatalf("retry: %v", err)
	}
	if err := s.processImageBuild(ctx, testBuildJob(t, ctx, s, owner, retry)); err != nil {
		t.Fatal(err)
	}
	finished, err := s.GetImageBuild(ctx, owner, retry.ID)
	if err != nil || finished.State != "succeeded" || p.launches != 1 {
		t.Fatalf("retry result: %+v %v", finished, err)
	}
	original, err := s.GetImageBuild(ctx, owner, b.ID)
	if err != nil || original.State != "cancelled" {
		t.Fatal("retry changed a past result")
	}
}

func TestPostgresImageBuildUnconfirmedCleanupFence(t *testing.T) {
	for _, mode := range []string{"receipt", "guest", "exhausted"} {
		t.Run(mode, func(t *testing.T) {
			s, ctx := integrationService(t)
			owner, p, slot, status := buildFixture(t, s, ctx)
			cmd := Command{Actor: owner, Key: "start", RequestID: NewID("req")}
			b, err := s.startImageBuild(ctx, cmd, imageArgs(slot))
			if err != nil {
				t.Fatal(err)
			}
			job := testBuildJob(t, ctx, s, owner, b)
			if mode == "exhausted" {
				if _, err := s.pool.Exec(ctx, "UPDATE image_builds SET state='building' WHERE tenant_id=$1 AND id=$2", owner.TenantID, b.ID); err != nil {
					t.Fatal(err)
				}
				if _, err := s.pool.Exec(ctx, "UPDATE operations SET lease_until=clock_timestamp()-interval '1 second',attempt_count=max_attempts+1 WHERE tenant_id=$1 AND id=$2", owner.TenantID, b.Operation); err != nil {
					t.Fatal(err)
				}
				if next, err := s.claimOperationKind(ctx, "exhaustion", operationLease, imageBuildOperation); err != nil || next != nil {
					t.Fatalf("unbounded claims: %v", err)
				}
			} else {
				if mode == "guest" {
					p.fail, p.refuseKill = true, true
				} else {
					status.Store(5)
				}
				if err := s.processImageBuild(ctx, job); err != nil {
					t.Fatal(err)
				}
			}
			final, err := s.GetImageBuild(ctx, owner, b.ID)
			if err != nil || final.State != "failed" || valueOrEmpty(final.Error) != "BUILD_CLEANUP_UNKNOWN" || final.Revision != nil {
				t.Fatalf("expected unknown termination, got %+v err=%v", final, err)
			}
			status.Store(0)
			cmd.Key = "blocked"
			_, err = s.startImageBuild(ctx, cmd, imageArgs(slot))
			var problem *Error
			if !errors.As(err, &problem) || problem.Code != "BUILD_CLEANUP_UNKNOWN" {
				t.Fatalf("unresolved slot reused: %v", err)
			}
			if _, err = s.ChangeOperation(ctx, cmd, b.Operation, nil, true); err == nil {
				t.Fatal("unresolved job retried as a generic operation")
			}
		})
	}
}

type defaultProbeFixture struct {
	buildProvider
	noLookup, differentBinary, useBusyBox bool
}

func (f defaultProbeFixture) Exec(ctx context.Context, ref runtime.Ref, c runtime.Command) (runtime.Exit, error) {
	output := func(value string) (runtime.Exit, error) { return runtime.Exit{Stdout: value}, nil }
	missing := func() (runtime.Exit, error) { return runtime.Exit{Code: 127}, nil }
	switch c.Executable {
	case "/usr/bin/python3":
		return output("Python 3.11.2")
	case "/usr/local/bin/python3":
		return output("Python 3.11.6")
	case "/bin/busybox":
		if len(c.Args) == 0 {
			return output("BusyBox v1.36.1 (fixture)")
		}
		if len(c.Args) != 2 || c.Args[0] != "which" || !f.useBusyBox {
			return missing()
		}
		c.Args = c.Args[1:]
	case "/usr/bin/which":
		if f.useBusyBox {
			return missing()
		}
	case "/usr/bin/readlink":
		if len(c.Args) == 2 && c.Args[0] == "-f" && c.Args[1] == "/bin/busybox" {
			if f.differentBinary {
				return output("/bin/busybox")
			}
			return output("/usr/bin/busybox")
		}
		return missing()
	default:
		return f.buildProvider.Exec(ctx, ref, c)
	}
	if f.noLookup || len(c.Args) != 1 {
		return missing()
	}
	switch c.Args[0] {
	case "python3":
		return output("/usr/local/bin/python3")
	case "busybox":
		return output("/usr/bin/busybox")
	}
	return missing()
}

func TestImageDefaultsMergedUsrAndMultipleInstallations(t *testing.T) {
	for name, input := range map[string]defaultProbeFixture{
		"merged usr":       {},
		"no which":         {useBusyBox: true},
		"unavailable":      {noLookup: true},
		"different binary": {differentBinary: true},
	} {
		t.Run(name, func(t *testing.T) {
			probe := probeRuntimeImage(t.Context(), &input, runtime.Ref{}, "")
			if len(probe.Tools) != 3 {
				t.Fatalf("expected two Python installations and BusyBox: %+v", probe.Tools)
			}
			for _, tool := range probe.Tools {
				want := !input.noLookup && (tool.Executable == "/usr/local/bin/python3" && tool.Version == "3.11.6" ||
					tool.Executable == "/bin/busybox" && !input.differentBinary)
				if tool.Default != want {
					t.Errorf("default path proof mismatch: %+v", tool)
				}
				if tool.Executable == "/usr/bin/python3" && tool.Version != "3.11.2" {
					t.Errorf("unexpected Python version: %+v", tool)
				}
			}
		})
	}
}
