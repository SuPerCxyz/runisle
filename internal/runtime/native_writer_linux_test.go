package runtime

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runisle/internal/guestarchive"
)

func TestNativeHostWriterFences(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "claims"), 0700); err != nil {
		t.Fatal(err)
	}
	start := func() *Native {
		n := &Native{cfg: NativeConfig{Root: root}, fingerprint: "host", direct: true, slots: make([]bool, 3), vms: map[string]*nativeVM{}}
		if err := n.recoverClaims(t.Context()); err != nil {
			t.Fatal(err)
		}
		return n
	}
	n := start()
	binding := guestarchive.Binding{WorkspaceID: "ws", IncarnationID: "one", Generation: 2, LeaseEpoch: 7}
	owner := NativeWorkspaceOwner{TenantID: "tenant", ProjectID: "project", SandboxID: "box", Binding: binding}
	reserve := func(id string, want string, owner *NativeWorkspaceOwner) Ref {
		t.Helper()
		vm, err := n.reserve(Instance{ID: id, State: "starting", EndAt: time.Now().Add(time.Minute)}, owner)
		if vm != nil {
			vm.mu.Unlock()
		}
		if want == "" {
			if err != nil {
				t.Fatal(err)
			}
		} else {
			e, ok := err.(*Error)
			if !ok || e.Code != want || !WasNotDispatched(e) {
				t.Fatalf("%s: want %s without dispatch, got %v", id, want, err)
			}
			if _, err := n.loadClaim(id); !os.IsNotExist(err) {
				t.Fatalf("%s: rejected writer left a claim", id)
			}
		}
		return Ref{ID: id, CreationKey: id}
	}
	first := reserve("first", "", &owner)
	reserve("replay", "SYNC_CONFLICT", &owner)
	owner.Binding.LeaseEpoch++
	owner.Binding.IncarnationID = "two"
	reserve("unverified", "WORKSPACE_BUSY", &owner)
	other := owner
	other.TenantID = "neighbor"
	second := reserve("neighbor", "", &other)
	plain := reserve("no-attachment", "", nil)
	if err := n.verifyArchiveWriter(first, binding, true); err != nil {
		t.Fatal(err)
	}
	later := binding
	later.Generation++
	if err := n.verifyArchiveWriter(first, later, false); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		ref     Ref
		binding guestarchive.Binding
	}{{first, owner.Binding}, {first, later}, {plain, binding}} {
		source := bytes.NewReader(make([]byte, 1024))
		_, err := n.ImportWorkspace(t.Context(), c.ref, guestarchive.Receipt{Binding: c.binding, Size: 1024, SHA256: strings.Repeat("0", 64)}, source)
		e, ok := err.(*Error)
		if !ok || e.Code != "SYNC_CONFLICT" || source.Len() != 1024 {
			t.Fatalf("untrusted archive was consumed: %v", err)
		}
	}
	for _, ref := range []Ref{first, second, plain} {
		if err := n.Kill(t.Context(), ref); err != nil {
			t.Fatal(err)
		}
	}
	n = start()
	old := owner
	old.Binding = binding
	reserve("stale", "SYNC_CONFLICT", &old)
	ref := reserve("current", "", &owner)
	var out bytes.Buffer
	_, err := n.ExportWorkspace(t.Context(), ref, binding, nil, &out)
	if e, ok := err.(*Error); !ok || e.Code != "SYNC_CONFLICT" || out.Len() != 0 {
		t.Fatalf("stale export: %v", err)
	}
	if err := n.Kill(t.Context(), ref); err != nil {
		t.Fatal(err)
	}
	n = start()
	reserve("stale-again", "SYNC_CONFLICT", &owner)
}
