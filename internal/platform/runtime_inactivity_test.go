package platform

import (
	"testing"
	"time"
)

func TestInactivitySettings(t *testing.T) {
	for _, bad := range []map[string]any{
		{"idle_shutdown_seconds": 0}, {"idle_delete_seconds": float64(1.5)}, {"idle_delete_seconds": 315360001},
		{"idle_shutdown_seconds": 1, "idle_action": "pause"}, {"idle_delete_seconds": 10, "idle_timeout_seconds": 2},
	} {
		if _, err := DecodeSandboxLifecyclePolicy(bad); err == nil {
			t.Fatal(bad)
		}
	}
	p, err := DecodeSandboxLifecyclePolicy(map[string]any{"idle_shutdown_seconds": 10, "idle_delete_seconds": 10})
	if err != nil || p.apply(&SandboxRuntimeBudget{}) == nil {
		t.Fatal("equal deadlines")
	}
	b := sandboxRecord{}
	b.Budget.InactivityEnabled = true
	b.Budget.InactivityAvailable = true
	b.State = "STOPPED"
	b.Readiness.DesiredState = "STOPPED"
	now := time.Now()
	b.HardExpiresAt = now.Add(-time.Minute * 10)
	b.renewColdDeadline(now)
	if !b.HardExpiresAt.Equal(now.Add(24 * time.Hour)) {
		t.Fatal("boot deadline not renewed")
	}
	fixed := now.Add(-time.Second)
	b.Budget.AbsoluteLimitAt = &fixed
	b.renewColdDeadline(now)
	if !b.HardExpiresAt.Equal(fixed) || b.powerWindow() {
		t.Fatal("explicit limit bypassed")
	}
	b.Budget.AbsoluteLimitAt = nil
	b.Budget.IdleDeleteAt = &fixed
	if b.powerWindow() {
		t.Fatal("idle deletion bypassed")
	}
	b.Budget = SandboxRuntimeBudget{}
	b.HardExpiresAt = fixed
	b.renewColdDeadline(now)
	if !b.HardExpiresAt.Equal(fixed) {
		t.Fatal("legacy limit altered")
	}
}
