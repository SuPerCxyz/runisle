// Package devmock exercises RunIsle's runtime adapter without a VM.
// No code in the production build imports this package.
package devmock

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"fmt"
	"sync"
	"time"

	"runisle/internal/runtime"
)

const (
	Kind         = "mock_development"
	Version      = "simulator/1"
	Build        = "mock:synthetic"
	maxCreations = 32
)

var _ runtime.Provider = (*MockProvider)(nil)

type record struct {
	request  runtime.CreateRequest
	instance runtime.Instance
	deleted  bool
}

// MockProvider only simulates control-plane lifecycle calls. It cannot execute
// programs, store workspaces, attest a Guest or impersonate another backend.
type MockProvider struct {
	mu          sync.Mutex
	fingerprint string
	loseReceipt bool
	created     map[string]*record
	now         func() time.Time
}

func failure(code string, status int) *runtime.Error {
	return &runtime.Error{Code: code, Status: status, Message: "Development simulation only."}
}

func uncertain(code string) *runtime.Error {
	e := failure(code, 503)
	e.Uncertain = true
	return e
}

// New requires an explicit development opt-in. A lost receipt is injected
// exactly once, after the first successful allocation.
func New(development, loseFirstReceipt bool) (*MockProvider, error) {
	if !development {
		return nil, failure("MOCK_DISABLED", 403)
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	return &MockProvider{
		fingerprint: fmt.Sprintf("%x", sha256.Sum256(nonce[:])),
		loseReceipt: loseFirstReceipt,
		created:     make(map[string]*record),
		now:         time.Now,
	}, nil
}

func (*MockProvider) Kind() string               { return Kind }
func (p *MockProvider) Fingerprint() string      { return p.fingerprint }
func (*MockProvider) AllowsGuestWorkspace() bool { return false }

func (p *MockProvider) VerifyScope(ctx context.Context) error {
	if p == nil || p.fingerprint == "" || p.created == nil || p.now == nil {
		return failure("MOCK_DISABLED", 403)
	}
	return ctx.Err()
}

func (p *MockProvider) Create(ctx context.Context, request runtime.CreateRequest) (runtime.Instance, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.VerifyScope(ctx); err != nil {
		return runtime.Instance{}, err
	}
	if request.Volume != nil || request.NativeWorkspace != nil || request.BuildRef != Build {
		return runtime.Instance{}, failure("UNSUPPORTED_CAPABILITY", 422)
	}
	if request.CreationKey == "" || len(request.CreationKey) > 128 || request.CPUCount < 1 ||
		request.MemoryMB < 1 || request.Timeout <= 0 {
		return runtime.Instance{}, failure("PROVIDER_REJECTED", 422)
	}
	now := p.now()
	if prior, ok := p.created[request.CreationKey]; ok {
		if prior.request != request || prior.deleted || !now.Before(prior.instance.EndAt) {
			return runtime.Instance{}, failure("PROVIDER_CONFLICT", 409)
		}
		return prior.instance, nil
	}
	until := now.Add(request.Timeout)
	if !request.HardDeadline.IsZero() && request.HardDeadline.Before(until) {
		until = request.HardDeadline
	}
	if !now.Before(until) {
		return runtime.Instance{}, failure("PROVIDER_REJECTED", 422)
	}
	if len(p.created) >= maxCreations {
		return runtime.Instance{}, failure("PROVIDER_CAPACITY", 503)
	}
	item := runtime.Instance{
		ID:    fmt.Sprintf("mock-%s-%d", p.fingerprint, len(p.created)+1),
		State: "running", CPUCount: request.CPUCount, MemoryMB: request.MemoryMB, EndAt: until,
	}
	p.created[request.CreationKey] = &record{request: request, instance: item}
	if p.loseReceipt {
		p.loseReceipt = false
		return runtime.Instance{}, uncertain("PROVIDER_OUTCOME_UNKNOWN")
	}
	return item, nil
}

func (p *MockProvider) FindCreation(ctx context.Context, key string) (runtime.Instance, error) {
	return p.lookup(ctx, runtime.Ref{CreationKey: key}, true, false)
}

func (p *MockProvider) Get(ctx context.Context, ref runtime.Ref) (runtime.Instance, error) {
	return p.lookup(ctx, ref, false, false)
}

func (p *MockProvider) lookup(ctx context.Context, ref runtime.Ref, find, remove bool) (runtime.Instance, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.VerifyScope(ctx); err != nil {
		return runtime.Instance{}, err
	}
	saved, known := p.created[ref.CreationKey]
	if !find && (!known || ref.ID != saved.instance.ID) {
		return runtime.Instance{}, uncertain("PROVIDER_OWNERSHIP_UNKNOWN")
	}
	if !known || saved.deleted || !p.now().Before(saved.instance.EndAt) {
		if known {
			saved.deleted = true
		}
		return runtime.Instance{}, failure("PROVIDER_NOT_FOUND", 404)
	}
	if remove {
		saved.deleted = true
	}
	return saved.instance, nil
}

func (p *MockProvider) Connect(ctx context.Context, ref runtime.Ref, timeout time.Duration) (runtime.Instance, error) {
	if timeout <= 0 {
		return runtime.Instance{}, failure("PROVIDER_REJECTED", 422)
	}
	// Observing a simulated connection must never add time to its budget.
	return p.Get(ctx, ref)
}

func (p *MockProvider) Kill(ctx context.Context, ref runtime.Ref) error {
	_, err := p.lookup(ctx, ref, false, true)
	if runtime.IsMissing(err) {
		return nil
	}
	return err
}

func (p *MockProvider) Probe(ctx context.Context, ref runtime.Ref, _ string) (runtime.Readiness, error) {
	if _, err := p.Get(ctx, ref); err != nil {
		return runtime.Readiness{}, err
	}
	return runtime.Readiness{}, uncertain("PROVIDER_STATE_UNKNOWN")
}

func (p *MockProvider) unsupported(ctx context.Context, ref runtime.Ref) error {
	if _, err := p.Get(ctx, ref); err != nil {
		return err
	}
	return failure("UNSUPPORTED_CAPABILITY", 422)
}

func (p *MockProvider) Exec(ctx context.Context, ref runtime.Ref, _ runtime.Command) (runtime.Exit, error) {
	return runtime.Exit{}, p.unsupported(ctx, ref)
}

func (p *MockProvider) ReconnectExec(ctx context.Context, ref runtime.Ref, _ string) (runtime.Exit, error) {
	return runtime.Exit{}, p.unsupported(ctx, ref)
}

func (p *MockProvider) TerminateExec(ctx context.Context, ref runtime.Ref, _ string) error {
	return p.unsupported(ctx, ref)
}
