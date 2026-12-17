package runtime

import (
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

func TestNativeHostLimitsValidation(t *testing.T) {
	valid := NativeHostLimits{MaxGuests: 100, MaxVCPU: 4, MaxMemoryMB: 8192, MaxDiskMB: 102400}
	if err := ValidateNativeHostLimits(valid); err != nil {
		t.Fatal(err)
	}
	for name, change := range map[string]func(*NativeHostLimits){
		"guests_zero": func(l *NativeHostLimits) { l.MaxGuests = 0 },
		"guests_max":  func(l *NativeHostLimits) { l.MaxGuests = NativeMaxGuests + 1 },
		"vcpu_zero":   func(l *NativeHostLimits) { l.MaxVCPU = 0 },
		"vcpu_max":    func(l *NativeHostLimits) { l.MaxVCPU = NativeMaxCPUCount + 1 },
		"memory_low":  func(l *NativeHostLimits) { l.MaxMemoryMB = NativeMinMemoryMiB - 1 },
		"memory_max":  func(l *NativeHostLimits) { l.MaxMemoryMB = NativeMaxMemoryMiB + 1 },
		"disk_low":    func(l *NativeHostLimits) { l.MaxDiskMB = NativeMinDiskMiB - 1 },
		"disk_max":    func(l *NativeHostLimits) { l.MaxDiskMB = NativeMaxDiskMiB + 1 },
	} {
		t.Run(name, func(t *testing.T) {
			value := valid
			change(&value)
			if err := ValidateNativeHostLimits(value); err == nil {
				t.Fatal("invalid limits accepted")
			}
		})
	}
}

func TestNativeLimitsFileRoundTripAndValidation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "host-limits.json")
	want := NativeHostLimits{MaxGuests: 100, MaxVCPU: 4, MaxMemoryMB: 8192, MaxDiskMB: 102400}
	if err := writeNativeHostLimits(path, want); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("unexpected limits file mode: %v %v", info, err)
	}
	got, err := readNativeHostLimits(path)
	if err != nil || got != want {
		t.Fatalf("limits round trip mismatch: %+v %v", got, err)
	}
	cfg := NativeConfig{MaxVMs: 2, MaxCPUCount: 1, MaxMemoryMB: 1024, MaxDiskMB: 0, LimitsFile: path}
	if err := applyNativeConfigLimits(&cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.MaxVMs != want.MaxGuests || cfg.MaxCPUCount != want.MaxVCPU || cfg.MaxMemoryMB != want.MaxMemoryMB || cfg.MaxDiskMB != want.MaxDiskMB {
		t.Fatalf("persisted limits did not override config: %+v", cfg)
	}
	defaults := NativeConfig{MaxVMs: 2, MaxCPUCount: 1, MaxMemoryMB: 1024}
	if err := applyNativeConfigLimits(&defaults); err != nil || defaults.MaxDiskMB != 102400 {
		t.Fatalf("legacy config disk default mismatch: %+v %v", defaults, err)
	}
	if err := os.Chmod(path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := readNativeHostLimits(path); err == nil {
		t.Fatal("group-readable limits file accepted")
	}
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(dir, "alias.json")
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := readNativeHostLimits(alias); err == nil {
		t.Fatal("symlink limits file accepted")
	}
	for name, raw := range map[string]string{
		"unknown_field": `{"max_guests":10,"max_vcpu":2,"max_memory_mb":1024,"max_disk_mb":1024,"extra":1}`,
		"missing_field": `{"max_guests":10,"max_vcpu":2,"max_memory_mb":1024}`,
		"out_of_range":  `{"max_guests":10,"max_vcpu":2,"max_memory_mb":1024,"max_disk_mb":256}`,
		"trailing":      `{"max_guests":10,"max_vcpu":2,"max_memory_mb":1024,"max_disk_mb":1024}{}`,
	} {
		t.Run(name, func(t *testing.T) {
			bad := filepath.Join(dir, name+".json")
			if err := os.WriteFile(bad, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			if _, err := readNativeHostLimits(bad); err == nil {
				t.Fatal("invalid limits file accepted")
			}
		})
	}
	if _, err := readNativeHostLimits(filepath.Join(dir, "missing.json")); !os.IsNotExist(err) {
		t.Fatalf("missing file error mismatch: %v", err)
	}
}

func TestNativeUpdateLimitsPersistsAndResizesSlots(t *testing.T) {
	path := filepath.Join(t.TempDir(), "host-limits.json")
	n := &Native{
		cfg:   NativeConfig{MaxVMs: 2, MaxCPUCount: 1, MaxMemoryMB: 1024, MaxDiskMB: 1024, LimitsFile: path},
		slots: []bool{true, true}, vms: map[string]*nativeVM{},
	}
	conflict := NativeHostLimits{MaxGuests: 1, MaxVCPU: 2, MaxMemoryMB: 1024, MaxDiskMB: 1024}
	err := n.updateLimits(conflict)
	problem, ok := err.(*Error)
	if !ok || problem.Status != http.StatusConflict {
		t.Fatalf("active slot shrink did not conflict: %v", err)
	}
	if _, err := os.Lstat(path); !os.IsNotExist(err) {
		t.Fatal("rejected limits were persisted")
	}
	if len(n.slots) != 2 || n.cfg.MaxVMs != 2 || n.cfg.MaxCPUCount != 1 {
		t.Fatal("rejected limits changed runtime state")
	}
	update := NativeHostLimits{MaxGuests: 4, MaxVCPU: 4, MaxMemoryMB: 8192, MaxDiskMB: 102400}
	if err := n.updateLimits(update); err != nil {
		t.Fatal(err)
	}
	if len(n.slots) != 4 || !n.slots[0] || !n.slots[1] || n.slots[2] || n.slots[3] {
		t.Fatalf("slot resize mismatch: %#v", n.slots)
	}
	if n.cfg.MaxVMs != 4 || n.cfg.MaxCPUCount != 4 || n.cfg.MaxMemoryMB != 8192 || n.cfg.MaxDiskMB != 102400 {
		t.Fatalf("limits were not applied: %+v", n.cfg)
	}
	saved, err := readNativeHostLimits(path)
	if err != nil || saved != update {
		t.Fatalf("persisted limits mismatch: %+v %v", saved, err)
	}
	reloaded := NativeConfig{MaxVMs: 2, MaxCPUCount: 1, MaxMemoryMB: 1024, MaxDiskMB: 0, LimitsFile: path}
	if err := applyNativeConfigLimits(&reloaded); err != nil || reloaded.MaxVMs != update.MaxGuests || reloaded.MaxCPUCount != update.MaxVCPU ||
		reloaded.MaxMemoryMB != update.MaxMemoryMB || reloaded.MaxDiskMB != update.MaxDiskMB {
		t.Fatalf("reload mismatch: %+v %v", reloaded, err)
	}
	n.slots[1] = true
	if err := n.updateLimits(NativeHostLimits{MaxGuests: 1, MaxVCPU: 4, MaxMemoryMB: 8192, MaxDiskMB: 102400}); err == nil {
		t.Fatal("lowering below the second active slot was accepted")
	}
	if err := n.updateLimits(NativeHostLimits{MaxGuests: 2, MaxVCPU: 4, MaxMemoryMB: 8192, MaxDiskMB: 102400}); err != nil {
		t.Fatal(err)
	}
	if len(n.slots) != 2 || !n.slots[0] || !n.slots[1] {
		t.Fatalf("shrink kept wrong slots: %#v", n.slots)
	}
	encoded, err := json.Marshal(n.limitsSnapshot())
	if err != nil || len(encoded) == 0 {
		t.Fatalf("limits snapshot failed: %s %v", encoded, err)
	}
	n.cfg.MaxVMs = 4
	n.slots = []bool{false, true, false, true}
	if err := n.updateLimits(NativeHostLimits{MaxGuests: 2, MaxVCPU: 4, MaxMemoryMB: 8192, MaxDiskMB: 102400}); err == nil {
		t.Fatal("lowering max_guests truncated an active higher slot")
	}
	if len(n.slots) != 4 || !n.slots[1] || !n.slots[3] {
		t.Fatalf("rejected shrink changed active slots: %#v", n.slots)
	}
	if err := n.updateLimits(NativeHostLimits{MaxGuests: 2, MaxVCPU: 0, MaxMemoryMB: 8192, MaxDiskMB: 102400}); err == nil {
		t.Fatal("invalid vCPU accepted")
	}
}
