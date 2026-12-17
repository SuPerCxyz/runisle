//go:build linux && amd64 && runisle_browser_fixture

package httpapi

import (
	"context"
	"encoding/json"
	"os"
	"sync/atomic"
	"testing"
	"time"

	"runisle/internal/runtime"
)

type observedNativeBrowser struct {
	*runtime.NativeClient
	valid    atomic.Int32
	attempts atomic.Int32
}

// Read the local test application's own receipt after the real runner exits,
// before the worker shuts down this same incarnation. Never change the exit.
func (g *observedNativeBrowser) Exec(ctx context.Context, ref runtime.Ref, cmd runtime.Command) (runtime.Exit, error) {
	result, err := g.NativeClient.Exec(ctx, ref, cmd)
	if len(cmd.Args) != 2 || cmd.Args[0] != "/opt/runisle-browser/run.cjs" || len(cmd.Args[1]) < 4 || cmd.Args[1][:2] == "--" {
		return result, err
	}
	g.attempts.Add(1)
	if err == nil && result.Code == 3 {
		report, readErr := g.NativeClient.ReadFile(ctx, ref, "guard-observation.json", 0, 1024)
		var counts map[string]int
		if readErr == nil && !report.Truncated && report.Size == int64(len(report.Content)) &&
			json.Unmarshal(report.Content, &counts) == nil && len(counts) == 2 && counts["redirected"] == 1 {
			if value, ok := counts["escaped"]; ok && value == 0 {
				g.valid.Add(1)
			}
		}
	}
	return result, err
}

func TestNativeBrowserOriginKVM(t *testing.T) {
	dsn, assets, state := os.Getenv("RUNISLE_TEST_DATABASE_URL"), os.Getenv("RUNISLE_NATIVE_PLAYWRIGHT_ASSETS"), os.Getenv("RUNISLE_NATIVE_PLAYWRIGHT_STATE")
	if dsn == "" || assets == "" || state == "" {
		t.Skip("run scripts/test-native-playwright.sh origin")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	t.Cleanup(cancel)
	binding := dagRuntimeBinding(t, ctx, assets, state, "origin", "root.ext4", "marker", 1, 1024)
	guest := &observedNativeBrowser{NativeClient: binding.Provider.(*runtime.NativeClient)}
	binding.Provider = guest
	t.Logf("origin root=%s guest=%s", binding.CatalogArtifact.RootFSDigest, binding.CatalogArtifact.GuestAgentDigest)
	exerciseBrowserGuard(t, ctx, dsn, binding, nil)
	if guest.attempts.Load() != 3 || guest.valid.Load() != 3 {
		t.Fatalf("missing origin count receipts or extra work: valid=%d attempts=%d", guest.valid.Load(), guest.attempts.Load())
	}
	t.Log("PE-036 3 confirmed Guest applications, one redirect each, zero requests on all three disallowed ports")
}
