package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"
	"time"

	"runisle/internal/guestarchive"
)

// An independent, network-free VM. A cold boot with a fresh scratch drive
// cannot demonstrate compare-and-swap on the previous drive.
func TestManagedHomeIsolatedKVM(t *testing.T) {
	if os.Getenv("RUNISLE_HOME_ACCEPTANCE") != "isolated-rocky" || os.Getenv("RUNISLE_HOME_CGROUP_PARENT") != "runisle-home71" {
		t.Skip("requires a dedicated disposable KVM node and cgroup")
	}
	var c struct{ Host NativeConfig }
	body, err := os.ReadFile("/etc/runisle/native-host.json")
	if err != nil || json.Unmarshal(body, &c) != nil {
		t.Fatal("missing test host configuration")
	}
	c.Host.Root, err = os.MkdirTemp("/root", "rg-")
	if err != nil {
		t.Fatal(err)
	}
	c.Host.ParentCgroup = "runisle-home71"
	c.Host.FirstUID += 8
	c.Host.FirstGID += 8
	c.Host.MaxVMs = 1
	c.Host.ImageFactory = nil
	t.Setenv("RUNISLE_NATIVE_EGRESS", "")
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	h, err := NewNative(ctx, c.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := h.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	cfg := GuestConfig{TenantID: "test", ProjectID: "prj_test", SandboxID: "sandbox_test", Generation: 1}
	req := CreateRequest{BuildRef: h.BuildRef(), CreationKey: imageKey(), Timeout: time.Minute, CPUCount: 1, MemoryMB: 384, Config: &cfg}
	inst, err := h.Create(ctx, req)
	if err != nil {
		t.Fatal(err)
	}
	ref := Ref{ID: inst.ID, CreationKey: req.CreationKey}
	ready, err := h.Probe(ctx, ref, c.Host.MarkerSHA256)
	if err != nil || !ready.BuildVerified {
		t.Fatal("guest identity", err)
	}
	t.Log("independent offline VM ready")
	digest := func(text string) string { return guestarchive.FileDigest([]byte(text)) }
	const initial = "[user]\nname = Initial\n"
	const manual = "[user]\nname = Manual\n"
	const updated = "[user]\nname = Updated\n"
	file := HomeFile{Path: ".gitconfig", Content: initial, SHA256: digest(initial)}
	cfg.HomeFiles = []HomeFile{file}
	if err = h.ApplyGuestConfig(ctx, ref, cfg); err != nil {
		t.Fatal(err)
	}
	check := func(want string) {
		t.Helper()
		f, err := h.ReadFile(ctx, ref, file.Path, 0, 1024)
		if err != nil || string(f.Content) != want || f.SHA256 != digest(want) {
			t.Fatal("unexpected file", err)
		}
	}
	check(initial)
	write := func(name string) {
		t.Helper()
		r, e := h.Exec(ctx, ref, Command{Tag: imageKey(), Executable: "/bin/busybox", Args: []string{"sh", "-c", `[ "$(/bin/busybox id -u)" = 1000 ] && printf '[user]\nname = %s\n' "$1" > .gitconfig`, "sh", name}, Directory: "/workspace", Timeout: 4 * time.Second})
		if e != nil || r.TimedOut || r.Code != 0 {
			t.Fatal("guest file edit failed", e)
		}
	}
	write("Manual")
	check(manual)
	next := HomeFile{Path: file.Path, PreviousSHA256: file.SHA256, Content: updated, SHA256: digest(updated)}
	remove := HomeFile{Path: file.Path, PreviousSHA256: file.SHA256}
	same := HomeFile{Path: file.Path, Content: manual, SHA256: digest(manual)}
	for _, change := range []HomeFile{next, remove, same} {
		var problem *Error
		if err := h.installHome(ctx, ref, []HomeFile{change}); !errors.As(err, &problem) || problem.Code != "GUEST_CONFIG_CONFLICT" || problem.Status != 409 {
			t.Fatal("expected managed file conflict", err)
		}
		check(manual)
	}
	t.Log("uid 1000 manual edit retained under update, delete and unmanaged same-content conflict")
	write("Initial")
	if err = h.installHome(ctx, ref, []HomeFile{next}); err != nil {
		t.Fatal(err)
	}
	check(updated)
	remove.PreviousSHA256 = next.SHA256
	if err = h.installHome(ctx, ref, []HomeFile{remove}); err != nil {
		t.Fatal(err)
	}
	if _, err = h.ReadFile(ctx, ref, file.Path, 0, 1024); !IsMissing(err) {
		t.Fatal("removal unconfirmed", err)
	}
	if err = h.Kill(ctx, ref); err != nil {
		t.Fatal(err)
	}
	t.Log("restored, updated, removed and released")
}
