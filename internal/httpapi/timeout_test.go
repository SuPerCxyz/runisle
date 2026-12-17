package httpapi

import (
	"testing"
	"time"
)

func TestRequestTimeoutAllowsSnapshotReclaimHashing(t *testing.T) {
	if got := requestTimeout("sandbox.snapshot.reclaim"); got != 3*time.Minute {
		t.Fatalf("snapshot reclaim timeout = %s", got)
	}
	if got := requestTimeout("sandbox.list"); got != 35*time.Second {
		t.Fatalf("ordinary API timeout changed: %s", got)
	}
	for _, action := range []string{"sandbox.artifact.save", "sandbox.artifact.download"} {
		if got := requestTimeout(action); got != 6*time.Hour {
			t.Fatalf("%s timeout = %s", action, got)
		}
	}
}
