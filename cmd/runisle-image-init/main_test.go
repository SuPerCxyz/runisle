//go:build linux

package main

import (
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"runisle/internal/nativeguest"
	"testing"
)

func TestRawExt4Format(t *testing.T) {
	path := filepath.Join(t.TempDir(), "candidate")
	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err = file.Truncate(16 << 20); err != nil {
		t.Fatal(err)
	}
	var sb [1024]byte
	le := binary.LittleEndian
	check := func(want bool) {
		t.Helper()
		if _, err := file.WriteAt(sb[:], 1024); err != nil {
			t.Fatal(err)
		}
		if rawExt4(path) != want {
			t.Fatalf("format check expected %t", want)
		}
	}
	check(false)
	le.PutUint16(sb[56:], 0xef53)
	le.PutUint32(sb[4:], 16<<10)
	check(false)
	le.PutUint32(sb[96:], 0x40)
	check(true)
	le.PutUint32(sb[24:], 2)
	check(false)
	le.PutUint32(sb[4:], 4096)
	check(true)
	le.PutUint32(sb[96:], 0xc0)
	le.PutUint32(sb[336:], 1)
	check(false)
}

func TestIdentityFree(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "etc", "ssh"), 0700))
	root, err := os.OpenRoot(dir)
	must(err)
	defer root.Close()
	must(root.WriteFile("etc/machine-id", nil, 0600))
	must(root.WriteFile("etc/ssh/sshd_config", nil, 0600))
	must(root.MkdirAll("var/lib/dbus", 0700))
	must(root.Symlink("/etc/machine-id", "var/lib/dbus/machine-id"))
	if !identityFree(root) {
		t.Fatal("clean placeholder rejected")
	}
	must(root.Remove("var/lib/dbus/machine-id"))
	for _, name := range []string{"etc/machine-id", "var/lib/dbus/machine-id", "var/lib/systemd/random-seed", "etc/ssh/ssh_host_ed25519_key", "root/.ssh/authorized_keys", "var/lib/cloud/instances/old"} {
		must(root.MkdirAll(filepath.Dir(name), 0700))
		must(root.WriteFile(name, []byte("fixture"), 0600))
		if identityFree(root) {
			t.Fatal("stale identity accepted", name)
		}
		must(root.Remove(name))
	}
}

func emptyDir(t *testing.T, root *os.Root, name string) os.FileInfo {
	t.Helper()
	info, err := root.Lstat(name)
	if err != nil || !info.IsDir() {
		t.Fatalf("%s is not a directory: %v", name, err)
	}
	dir, err := root.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	_, readErr := dir.Readdirnames(1)
	if closeErr := dir.Close(); closeErr != nil {
		t.Fatal(closeErr)
	}
	if readErr != io.EOF {
		t.Fatalf("%s is not empty: %v", name, readErr)
	}
	return info
}

func TestAutoCleanupWhitelist(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(dir)
	must(err)
	defer root.Close()
	for _, name := range []string{
		"dev/pts/old", "run/runisle.pid", "tmp/cache/data", "workspace/project/file", "proc/1/status",
		"root/.ssh/authorized_keys", "root/.viminfo", "root/.bash_history",
		"var/lib/systemd/random-seed", "var/lib/cloud/instances/old",
		"etc/ssh/ssh_host_ed25519_key", "etc/ssh/ssh_host_ed25519_key.pub", "etc/ssh/ssh_host_dir/nested",
		"root/keep.txt", "etc/ssh/sshd_config", "etc/ssh/known_hosts", "var/lib/cloud/other/keep",
	} {
		must(root.MkdirAll(filepath.Dir(name), 0755))
		must(root.WriteFile(name, []byte("fixture"), 0644))
	}
	must(root.WriteFile("etc/machine-id", []byte("stale-machine-id"), 0644))
	must(root.MkdirAll("var/lib/dbus", 0755))
	must(root.WriteFile("var/lib/dbus/machine-id", []byte("stale-dbus-id"), 0644))

	must(autoCleanup(root))

	for _, name := range []string{"dev", "run", "proc", "workspace", "tmp"} {
		info := emptyDir(t, root, name)
		if name == "tmp" && (info.Mode()&os.ModeSticky == 0 || info.Mode().Perm() != 0777) {
			t.Fatalf("tmp mode is %v, want 01777", info.Mode())
		}
	}
	for _, name := range []string{
		"root/.ssh", "root/.viminfo", "root/.bash_history",
		"var/lib/systemd/random-seed", "var/lib/cloud/instances",
		"etc/ssh/ssh_host_ed25519_key", "etc/ssh/ssh_host_ed25519_key.pub", "etc/ssh/ssh_host_dir",
	} {
		if _, err := root.Lstat(name); !os.IsNotExist(err) {
			t.Fatalf("%s was not removed: %v", name, err)
		}
	}
	for _, name := range []string{"root/keep.txt", "etc/ssh/sshd_config", "etc/ssh/known_hosts", "var/lib/cloud/other/keep"} {
		if _, err := root.Lstat(name); err != nil {
			t.Fatalf("preserved path %s: %v", name, err)
		}
	}
	machineID, err := root.Lstat("etc/machine-id")
	if err != nil || !machineID.Mode().IsRegular() || machineID.Size() != 0 || machineID.Mode().Perm() != 0444 {
		t.Fatalf("machine-id not reset: %v %v", machineID, err)
	}
	link, err := root.Readlink("var/lib/dbus/machine-id")
	if err != nil || link != "../../../etc/machine-id" {
		t.Fatalf("dbus machine-id link = %q, %v", link, err)
	}
	if runtimeDirsProblem(root) != "" || !identityFree(root) {
		t.Fatal("cleaned root failed existing checks")
	}
}

func TestAutoCleanupKeepsCanonicalDBusLinks(t *testing.T) {
	for _, want := range []string{"/etc/machine-id", "../../../etc/machine-id"} {
		dir := t.TempDir()
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := root.MkdirAll("var/lib/dbus", 0755); err != nil {
			t.Fatal(err)
		}
		if err := root.MkdirAll("etc", 0755); err != nil {
			t.Fatal(err)
		}
		if err := root.WriteFile("etc/machine-id", []byte("stale"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := root.Symlink(want, "var/lib/dbus/machine-id"); err != nil {
			t.Fatal(err)
		}
		if err := autoCleanup(root); err != nil {
			t.Fatal(err)
		}
		got, err := root.Readlink("var/lib/dbus/machine-id")
		if err != nil || got != want {
			t.Fatalf("canonical dbus link %q rewritten to %q: %v", want, got, err)
		}
		if !identityFree(root) {
			t.Fatal("canonical dbus link rejected")
		}
		_ = root.Close()
	}
}

func TestAutoCleanupDoesNotEscapeTarget(t *testing.T) {
	outside := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	sentinel := filepath.Join(outside, "sentinel")
	must(os.WriteFile(sentinel, []byte("outside"), 0600))
	must(os.MkdirAll(filepath.Join(outside, "dir"), 0700))
	must(os.WriteFile(filepath.Join(outside, "dir", "keep"), []byte("outside"), 0600))
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	must(err)
	defer root.Close()
	must(root.Symlink(outside, "tmp"))
	must(root.Symlink(sentinel, "run"))
	must(root.MkdirAll("root", 0755))
	must(root.Symlink(filepath.Join(outside, "dir"), "root/.ssh"))
	must(root.MkdirAll("var/lib/cloud", 0755))
	must(root.Symlink(filepath.Join(outside, "dir"), "var/lib/cloud/instances"))
	must(root.MkdirAll("etc/ssh", 0755))
	must(root.Symlink(sentinel, "etc/ssh/ssh_host_ed25519_key"))
	must(root.Symlink(sentinel, "etc/machine-id"))
	must(root.MkdirAll("var/lib/dbus", 0755))
	must(root.Symlink(sentinel, "var/lib/dbus/machine-id"))

	must(autoCleanup(root))

	if data, err := os.ReadFile(sentinel); err != nil || string(data) != "outside" {
		t.Fatalf("outside sentinel changed: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(outside, "dir", "keep")); err != nil {
		t.Fatalf("outside directory changed: %v", err)
	}
	for _, name := range []string{"tmp", "run", "root/.ssh", "etc/machine-id", "etc/ssh/ssh_host_ed25519_key", "var/lib/cloud/instances"} {
		info, err := root.Lstat(name)
		if err != nil {
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			t.Fatalf("%s still a symlink", name)
		}
	}
	if info, err := root.Lstat("tmp"); err != nil || !info.IsDir() {
		t.Fatalf("tmp was not recreated: %v %v", info, err)
	}
	if info, err := root.Lstat("etc/machine-id"); err != nil || !info.Mode().IsRegular() || info.Size() != 0 {
		t.Fatalf("machine-id was not replaced safely: %v %v", info, err)
	}
	if link, err := root.Readlink("var/lib/dbus/machine-id"); err != nil || link != "../../../etc/machine-id" {
		t.Fatalf("dbus machine-id link = %q, %v", link, err)
	}
	if !identityFree(root) {
		t.Fatal("cleaned root failed identity check")
	}
}

func TestAutoCleanupRefusesSymlinkedSSHDirectory(t *testing.T) {
	outside := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(outside, "ssh_host_key"), []byte("outside"), 0600))
	dir := t.TempDir()
	root, err := os.OpenRoot(dir)
	must(err)
	defer root.Close()
	must(root.MkdirAll("etc", 0755))
	must(root.Symlink(outside, "etc/ssh"))
	if err := autoCleanup(root); err == nil {
		t.Fatal("symlinked etc/ssh accepted")
	}
	if _, err := os.Stat(filepath.Join(outside, "ssh_host_key")); err != nil {
		t.Fatalf("outside ssh directory changed: %v", err)
	}
	if got := prepareRoot(root, nativeguest.ImageAction{AutoCleanup: true}, nil); got != "cleanup" {
		t.Fatalf("prepareRoot returned %q, want cleanup", got)
	}
}

func TestPrepareRootAutoCleanupGate(t *testing.T) {
	setup := func(t *testing.T) (string, *os.Root) {
		t.Helper()
		dir := t.TempDir()
		root, err := os.OpenRoot(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"tmp/stale", "root/.ssh/authorized_keys", "etc/ssh/ssh_host_ed25519_key"} {
			if err := root.MkdirAll(filepath.Dir(name), 0755); err != nil {
				t.Fatal(err)
			}
			if err := root.WriteFile(name, []byte("stale"), 0644); err != nil {
				t.Fatal(err)
			}
		}
		return dir, root
	}
	dir, root := setup(t)
	if got := prepareRoot(root, nativeguest.ImageAction{}, nil); got != "dirty" {
		t.Fatalf("strict prepareRoot returned %q, want dirty", got)
	}
	if _, err := os.Lstat(filepath.Join(dir, "tmp", "stale")); err != nil {
		t.Fatal("strict mode removed dirty content")
	}
	_ = root.Close()

	dir, root = setup(t)
	if got := prepareRoot(root, nativeguest.ImageAction{AutoCleanup: true}, nil); got != "marker" {
		t.Fatalf("auto-cleanup prepareRoot returned %q, want marker", got)
	}
	if _, err := os.Lstat(filepath.Join(dir, "root", ".ssh")); !os.IsNotExist(err) {
		t.Fatal("auto cleanup did not remove root .ssh")
	}
	if runtimeDirsProblem(root) != "" || !identityFree(root) {
		t.Fatal("auto cleanup did not pass original checks")
	}
	_ = root.Close()
}
