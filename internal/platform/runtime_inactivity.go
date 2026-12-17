package platform

import (
	"encoding/json"
	"time"

	"runisle/internal/runtime"
)

const (
	inactivityDeleteReason       = "idle_delete_seconds"
	defaultShutdownSeconds int64 = 1800
	defaultDeleteSeconds   int64 = 259200
	nativeBootLimit              = 24 * time.Hour
)

// A present JSON null disables one timer. Missing values retain the old
// settings on PATCH, or inherit the self-service defaults on creation.
type InactivitySettings struct {
	Shutdown json.RawMessage `json:"idle_shutdown_seconds,omitempty"`
	Delete   json.RawMessage `json:"idle_delete_seconds,omitempty"`
}

func (p InactivitySettings) set() bool { return p.Shutdown != nil || p.Delete != nil }

func (p InactivitySettings) apply(b *SandboxRuntimeBudget) error {
	for _, field := range []struct {
		raw json.RawMessage
		dst **int64
	}{
		{p.Shutdown, &b.IdleTimeoutSeconds}, {p.Delete, &b.IdleDeleteSeconds},
	} {
		if field.raw == nil {
			continue
		}
		if json.Unmarshal(field.raw, field.dst) != nil || *field.dst != nil && (**field.dst < 1 || **field.dst > maxLifecycleSeconds) {
			return Invalid("Specify a positive inactivity duration in seconds or null.")
		}
	}
	if b.IdleTimeoutSeconds != nil && b.IdleDeleteSeconds != nil && *b.IdleTimeoutSeconds >= *b.IdleDeleteSeconds {
		return Invalid("Idle deletion must occur later than idle shutdown.")
	}
	return nil
}

func configureInactivity(input *CreateSandbox, provider runtime.Provider, selfService bool, user string) (*string, *int64, *time.Time, error) {
	legacy := input.IdleTimeoutSeconds != nil || input.IdleAction != nil
	if !selfService || provider.Kind() != runtime.NativeKind || !supportsStop(provider) {
		if input.InactivitySettings.set() {
			return nil, nil, nil, Unsupported("Independent idle timers require a shutdown-capable self-service Native sandbox.")
		}
		return nil, nil, nil, nil
	}
	if legacy {
		return &user, nil, input.HardExpiresAt, nil
	}
	shutdown, remove, stop := defaultShutdownSeconds, defaultDeleteSeconds, "stop"
	b := SandboxRuntimeBudget{IdleTimeoutSeconds: &shutdown, IdleDeleteSeconds: &remove}
	if err := input.InactivitySettings.apply(&b); err != nil {
		return nil, nil, nil, err
	}
	input.IdleTimeoutSeconds, input.IdleAction = b.IdleTimeoutSeconds, &stop
	return &user, b.IdleDeleteSeconds, input.HardExpiresAt, nil
}

func (b sandboxRecord) publicBudget() SandboxRuntimeBudget {
	v := b.Budget
	if v.InactivityEnabled {
		v.IdleShutdownSeconds = v.IdleTimeoutSeconds
		if b.State == "RUNNING" && b.Readiness.DesiredState == "RUNNING" {
			v.IdleShutdownAt = v.IdleDeadlineAt
		}
		v.IdleTimeoutSeconds, v.IdleAction, v.IdleDeadlineAt = nil, nil, nil
		if b.State == "DELETED" {
			v.IdleDeleteAt = nil
		}
	}
	return v
}

func (b sandboxRecord) idleDeletionDue(now time.Time) bool {
	return b.Budget.IdleDeleteAt != nil && !now.Before(*b.Budget.IdleDeleteAt)
}

func (b *sandboxRecord) renewColdDeadline(now time.Time) {
	if !b.Budget.InactivityAvailable || checkColdStartState(*b) != nil {
		return
	}
	end := now.Add(nativeBootLimit)
	if b.Budget.AbsoluteLimitAt != nil {
		end = minDeadline(end, *b.Budget.AbsoluteLimitAt)
	}
	b.HardExpiresAt = end
}

func (b sandboxRecord) powerWindow() bool {
	now := time.Now()
	b.renewColdDeadline(now)
	return !b.idleDeletionDue(now) && now.Before(b.accessDeadline())
}

// Only a deliberate legacy pair switches a new sandbox to a single action.
// Null legacy form defaults must not clear an independent timer.
func (p SandboxLifecyclePolicy) updatedBudget(b SandboxRuntimeBudget) (SandboxRuntimeBudget, error) {
	legacy := p.IdleAction != nil || p.IdleTimeout != nil
	if p.set() && !b.InactivityAvailable {
		return b, Unsupported("Independent timers are unavailable for this sandbox.")
	}
	if b.InactivityEnabled && p.IdleAction == nil && string(p.IdleTimeout) == "null" {
		p.IdleTimeout = nil
		legacy = false
	}
	if b.InactivityAvailable && (p.set() || legacy) && !b.CanManageInactivity {
		return b, Forbidden()
	}
	if b.InactivityEnabled && legacy {
		if p.IdleAction == nil || p.IdleTimeout == nil || string(p.IdleTimeout) == "null" {
			return b, Invalid("Switching modes requires a legacy action and a positive idle timeout.")
		}
		b.InactivityEnabled = false
		b.IdleDeleteSeconds = nil
	}
	if p.set() && !b.InactivityEnabled {
		shutdown, remove, stop := defaultShutdownSeconds, defaultDeleteSeconds, "stop"
		b.InactivityEnabled = true
		b.IdleTimeoutSeconds, b.IdleDeleteSeconds, b.IdleAction = &shutdown, &remove, &stop
	}
	next, err := p.runtimeSettings(b)
	if err != nil {
		return b, err
	}
	if err := p.apply(&next); err != nil {
		return b, err
	}
	return next, nil
}
