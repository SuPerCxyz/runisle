package repobroker

import (
	"bytes"
	"crypto/rand"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVaultScope(t *testing.T) {
	const fp = "SHA256:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	id := Identity{"tenant", "user", "project", "access", Target{"example.test", 22, "git", "org/repo.git", fp}, "ssh_password", 1}
	v, e := newVault(make([]byte, 32))
	if e != nil {
		t.Fatal(e)
	}
	sample := []byte(rand.Text())
	seal := func() []byte {
		t.Helper()
		b, err := v.protect(t.Context(), id, sample)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	b := seal()
	if bytes.Equal(b, seal()) || bytes.Contains(b, sample) {
		t.Fatal("missing nonce or plaintext retained")
	}
	if raw, err := v.reveal(id, b); err != nil || !bytes.Equal(raw, sample) {
		t.Fatal("roundtrip failed")
	}
	for _, edit := range []func(*Identity){
		func(i *Identity) { i.Tenant += "2" }, func(i *Identity) { i.User += "2" }, func(i *Identity) { i.Project += "2" }, func(i *Identity) { i.Access += "2" },
		func(i *Identity) { i.Revision++ }, func(i *Identity) { i.Target.Path += "2" }, func(i *Identity) { i.Target.Port++ }, func(i *Identity) { i.Kind = "ssh_private_key" },
	} {
		clone := id
		edit(&clone)
		if _, e = v.reveal(clone, b); e == nil {
			t.Fatal("wrong scope accepted")
		}
	}
	b[len(b)-1] ^= 1
	if _, e = v.reveal(id, b); e == nil {
		t.Fatal("tampered blob accepted")
	}
	dir := t.TempDir()
	env, err := configureSSH(dir, id.Target, "10.223.72.5", id.Kind, sample)
	if err != nil {
		t.Fatal(err)
	}
	policy, err := os.ReadFile(filepath.Join(dir, "ssh_config"))
	if err != nil || bytes.Contains(policy, sample) || strings.Contains(strings.Join(env, " "), string(sample)) || !bytes.Contains(policy, []byte("StrictHostKeyChecking yes")) {
		t.Fatal("invalid client settings")
	}
	for _, bad := range []string{"", "/", "a/../b", "-a", "a b", "a\nb"} {
		copy := id.Target
		copy.Path = bad
		if copy.Valid() {
			t.Fatal("invalid path accepted")
		}
	}
	for _, bad := range []string{"", "--all", "refs/heads/../bad", "refs/heads/x.lock", "refs/heads/*", "refs/heads/feature:dev"} {
		if ValidRef(bad) {
			t.Fatal("invalid ref accepted")
		}
	}
	var out capture
	if _, err = io.Copy(&out, strings.NewReader(strings.Repeat("x", 32769))); err == nil {
		t.Fatal("unbounded command output")
	}
}
