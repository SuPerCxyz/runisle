package runtime

import (
	"context"
	"net/http"
	"time"
)

var (
	_ E2BLifecycle       = (*E2B)(nil)
	_ E2BRunningDeadline = (*E2B)(nil)
)

// HibernateMemory asks E2B to retain memory and disk state. The receipt only describes the observed provider state.
func (e *E2B) HibernateMemory(ctx context.Context, ref Ref) (Instance, error) {
	sandbox, err := e.owned(ctx, ref)
	if err != nil {
		return Instance{}, err
	}
	if sandbox.view().MemoryReady {
		return sandbox.view(), nil
	}
	if sandbox.State != "running" {
		return sandbox.view(), &Error{Code: "PROVIDER_STATE_CONFLICT", Message: "Memory hibernation requires a running sandbox.", Status: 409}
	}
	err = e.apiRequest(ctx, http.MethodPost, "/sandboxes/"+ref.ID+"/pause", nil, "",
		map[string]bool{"memory": true, "requireHealthyGuest": true}, nil, http.StatusNoContent)
	if err != nil && !IsUncertain(err) {
		return Instance{}, err
	}
	paused, err := e.owned(ctx, ref)
	if err != nil || !paused.view().MemoryReady {
		return Instance{}, unconfirmedE2BLifecycle()
	}

	return paused.view(), nil
}

func (e *E2B) ResumeMemory(ctx context.Context, ref Ref, deadline time.Time) (Instance, error) {
	sandbox, err := e.owned(ctx, ref)
	if err != nil {
		return Instance{}, err
	}
	if sandbox.State != "paused" || !sandbox.view().MemoryReady {
		return sandbox.view(), &Error{Code: "PROVIDER_STATE_CONFLICT", Message: "The sandbox does not have an eligible paused Guest for memory resume.", Status: 409}
	}
	if sandbox.ExpiresAt != nil && !time.Now().Before(*sandbox.ExpiresAt) {
		return sandbox.view(), &Error{Code: "EXPIRED", Message: "The E2B paused retention deadline elapsed.", Status: 409}
	}
	seconds, err := remainingE2BTimeout(deadline)
	if err != nil {
		return Instance{}, err
	}
	payload := struct {
		Timeout int  `json:"timeout"`
		Memory  bool `json:"memory"`
	}{Timeout: seconds, Memory: true}
	var resumed e2bInstance
	if err := e.apiRequest(ctx, http.MethodPost, "/v2/sandboxes/"+ref.ID+"/connect", nil, "", payload, &resumed, http.StatusCreated); err != nil && !IsUncertain(err) {
		return Instance{}, err
	}
	if resumed.ID != "" && resumed.ID != ref.ID {
		return Instance{}, protocolFailure()
	}
	return e.ShortenDeadline(ctx, ref, deadline)
}

func (e *E2B) SetPausedRetention(ctx context.Context, ref Ref, seconds *int64) (Instance, error) {
	sandbox, err := e.owned(ctx, ref)
	if err != nil {
		return Instance{}, err
	}
	if sameRetention(sandbox.PausedRetention, seconds) {
		return sandbox.view(), nil
	}
	input := struct {
		Seconds *int64 `json:"pausedRetentionSeconds"`
	}{Seconds: seconds}
	if err := e.apiRequest(ctx, http.MethodPut, "/sandboxes/"+ref.ID+"/paused-retention", nil, "", input, nil, http.StatusNoContent); err != nil && !IsUncertain(err) {
		return Instance{}, err
	}
	observed, err := e.owned(ctx, ref)
	if err != nil || !sameRetention(observed.PausedRetention, seconds) ||
		observed.State == "paused" && (observed.ExpiresAt == nil) != (seconds == nil) {
		return Instance{}, unconfirmedE2BLifecycle()
	}
	return observed.view(), nil
}

func sameRetention(left, right *int64) bool {
	return left == nil && right == nil || left != nil && right != nil && *left == *right
}

// ShortenDeadline preserves an earlier provider expiry unless a policy
// mutation explicitly authorizes a replacement for the cumulative budget.
func (e *E2B) ShortenDeadline(ctx context.Context, ref Ref, deadline time.Time) (Instance, error) {
	return e.updateRunningDeadline(ctx, ref, deadline, false)
}

func (e *E2B) SetRunningDeadline(ctx context.Context, ref Ref, deadline time.Time) (Instance, error) {
	return e.updateRunningDeadline(ctx, ref, deadline, true)
}

func (e *E2B) updateRunningDeadline(ctx context.Context, ref Ref, deadline time.Time, replace bool) (Instance, error) {
	sandbox, err := e.owned(ctx, ref)
	if err != nil {
		return Instance{}, err
	}
	if sandbox.State != "running" || sandbox.EndAt.IsZero() {
		return Instance{}, unconfirmedE2BLifecycle()
	}
	if !time.Now().Before(deadline) {
		return sandbox.view(), &Error{Code: "EXPIRED", Message: "The sandbox deadline elapsed.", Status: 409}
	}
	nearDeadline := func(end time.Time) bool {
		// Provider timeout is whole seconds. Allow truncation and one second for dispatch.
		return end.After(time.Now()) && !end.After(deadline) && (!replace || end.After(deadline.Add(-3*time.Second)))
	}
	if nearDeadline(sandbox.EndAt) {
		return sandbox.view(), nil
	}
	seconds, err := remainingE2BTimeout(deadline)
	if err != nil {
		return Instance{}, err
	}
	if err := e.apiRequest(ctx, http.MethodPost, "/sandboxes/"+ref.ID+"/timeout", nil, "", map[string]int{"timeout": seconds}, nil, http.StatusNoContent); err != nil && !IsUncertain(err) {
		return Instance{}, err
	}
	observed, err := e.owned(ctx, ref)
	if err != nil || observed.State != "running" || !nearDeadline(observed.EndAt) {
		return Instance{}, unconfirmedE2BLifecycle()
	}
	return observed.view(), nil
}

func remainingE2BTimeout(deadline time.Time) (int, error) {
	// Provider timeouts are measured at receipt, so reserve one second for dispatch.
	return ttlSeconds(time.Until(deadline) - time.Second)
}

func unconfirmedE2BLifecycle() *Error {
	return &Error{Code: "PROVIDER_TRANSITION_UNVERIFIED", Message: "The E2B lifecycle transition or deadline was not confirmed.", Status: 503, Uncertain: true}
}
