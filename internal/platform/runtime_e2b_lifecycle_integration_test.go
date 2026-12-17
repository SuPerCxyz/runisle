package platform

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"runisle/internal/runtime"
)

type e2bReclaimFixture struct {
	runtime.Provider
	instance      runtime.Instance
	pauseEffects  int
	resumeEffects int
}

func (*e2bReclaimFixture) Kind() string                      { return runtime.E2BKind }
func (*e2bReclaimFixture) Fingerprint() string               { return "fixture-e2b-reclaim" }
func (*e2bReclaimFixture) VerifyScope(context.Context) error { return nil }

func (p *e2bReclaimFixture) Create(_ context.Context, request runtime.CreateRequest) (runtime.Instance, error) {
	p.instance = runtime.Instance{ID: request.CreationKey, State: "running", CPUCount: 1, MemoryMB: 512,
		EndAt: time.Now().Add(request.Timeout - time.Second)}
	return p.instance, nil
}

func (p *e2bReclaimFixture) Get(_ context.Context, ref runtime.Ref) (runtime.Instance, error) {
	if ref.ID != p.instance.ID || ref.CreationKey != p.instance.ID {
		return runtime.Instance{}, &runtime.Error{Code: "PROVIDER_NOT_FOUND", Status: 404}
	}
	return p.instance, nil
}

func (*e2bReclaimFixture) Probe(context.Context, runtime.Ref, string) (runtime.Readiness, error) {
	return runtime.Readiness{GuestAgentReady: true, BuildVerified: true}, nil
}

func (p *e2bReclaimFixture) HibernateMemory(context.Context, runtime.Ref) (runtime.Instance, error) {
	p.pauseEffects++
	until := time.Now().Add(time.Hour)
	p.instance.State, p.instance.PausedUntil, p.instance.PauseMode, p.instance.MemoryReady = "paused", &until, "full", true
	p.instance.EndAt = time.Time{}
	return runtime.Instance{}, &runtime.Error{Code: "PROVIDER_UNAVAILABLE", Status: 503, Uncertain: true}
}

func (p *e2bReclaimFixture) ResumeMemory(_ context.Context, _ runtime.Ref, deadline time.Time) (runtime.Instance, error) {
	p.resumeEffects++
	p.instance.State, p.instance.PausedUntil, p.instance.PauseMode, p.instance.MemoryReady = "running", nil, "", false
	p.instance.EndAt = deadline.Add(-time.Second)
	return runtime.Instance{}, &runtime.Error{Code: "PROVIDER_UNAVAILABLE", Status: 503, Uncertain: true}
}

func (p *e2bReclaimFixture) ShortenDeadline(_ context.Context, _ runtime.Ref, deadline time.Time) (runtime.Instance, error) {
	p.instance.EndAt = deadline.Add(-time.Second)
	return p.instance, nil
}

func (p *e2bReclaimFixture) SetPausedRetention(_ context.Context, _ runtime.Ref, seconds *int64) (runtime.Instance, error) {
	p.instance.Retention = seconds
	return p.instance, nil
}

func TestE2BLifecycleReclaimObservesWithoutDispatchingAgain(t *testing.T) {
	s, ctx, cmd, project, _ := storageFixture(t)
	provider := new(e2bReclaimFixture)
	if err := s.ConfigureRuntime(ctx, RuntimeBinding{TenantID: cmd.Actor.TenantID, InstanceID: "reclaim-host", TemplateRevisionID: "reclaim-image",
		BuildRef: "studio/template:a31d2d87-c198-4686-b5db-a637b5c0c109", BuildMarkerSHA256: strings.Repeat("a", 64), Provider: provider}); err != nil {
		t.Fatal(err)
	}
	cmd.Key = "create"
	create, err := s.CreateSandbox(ctx, cmd, CreateSandbox{ProjectID: project.ID, TemplateID: "reclaim-image"})
	if err != nil {
		t.Fatal(err)
	}
	claimJob := func(id, worker string) *claim {
		t.Helper()
		job, err := s.claimOperation(ctx, worker, time.Minute)
		if err != nil || job == nil || job.ID != id {
			t.Fatalf("claim %s: %+v %v", id, job, err)
		}
		return job
	}
	process := func(job *claim) {
		t.Helper()
		if err := s.processOperation(ctx, job); err != nil {
			t.Fatal(err)
		}
	}
	process(claimJob(create.ID, "create"))
	id := *create.ResourceID
	read := func(state string, ready bool) sandboxRecord {
		t.Helper()
		box, err := readSandbox(ctx, s.pool, cmd.Actor, id, false)
		if err != nil || box.State != state || box.Readiness.GuestAgentReady != ready {
			t.Fatalf("expected %s (ready=%t), got %s (ready=%t): %v", state, ready, box.State, box.Readiness.GuestAgentReady, err)
		}
		return box
	}
	before := read("RUNNING", true)
	for _, transition := range []struct{ action, inProgress, done string }{
		{"pause", "HIBERNATING", "HIBERNATED"}, {"unhibernate", "RESUMING", "RUNNING"},
	} {
		cmd.Key = transition.action
		operation, err := s.SandboxLifecycle(ctx, cmd, id, transition.action, "", "", nil)
		if err != nil {
			t.Fatal(err)
		}
		first := claimJob(operation.ID, "first")
		process(first)
		unknown := read(transition.inProgress, false)
		if unknown.Readiness.IncarnationID != before.Readiness.IncarnationID {
			t.Fatal("unconfirmed resume advanced the incarnation")
		}
		if _, err := s.pool.Exec(ctx, `UPDATE operations SET available_at=clock_timestamp()-interval '1 second' WHERE tenant_id=$1 AND id=$2`,
			cmd.Actor.TenantID, operation.ID); err != nil {
			t.Fatal(err)
		}
		next := claimJob(operation.ID, "replacement")
		if next.Epoch <= first.Epoch || !errors.Is(s.processOperation(ctx, first), errLeaseLost) {
			t.Fatal("the expired worker was not fenced")
		}
		process(next)
		read(transition.done, transition.done == "RUNNING")
	}
	final := read("RUNNING", true)
	if provider.pauseEffects != 1 || provider.resumeEffects != 1 || final.Readiness.IncarnationID == before.Readiness.IncarnationID ||
		final.Ownership != before.Ownership+1 || final.ref() != before.ref() {
		t.Fatalf("E2B recovery repeated a transition or failed to advance ownership: pause=%d resume=%d", provider.pauseEffects, provider.resumeEffects)
	}
}
