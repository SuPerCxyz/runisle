package repobroker

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"
)

var ErrInput = errors.New("invalid repository input")
var ErrUnavailable = errors.New("repository broker unavailable")

type vault struct {
	seal  cipher.AEAD
	proof []byte
}

func openVault(path string) (*vault, error) {
	if os.Geteuid() == 0 || !filepath.IsAbs(path) {
		return nil, ErrUnavailable
	}
	f, e := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, ErrUnavailable
	}
	defer f.Close()
	info, e := f.Stat()
	if e != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0400 || info.Size() != 32 {
		return nil, ErrUnavailable
	}
	st := info.Sys().(*syscall.Stat_t)
	if st.Nlink != 1 || int(st.Uid) != os.Geteuid() {
		return nil, ErrUnavailable
	}
	master := make([]byte, 32)
	defer clear(master)
	if _, e = f.ReadAt(master, 0); e != nil {
		return nil, ErrUnavailable
	}
	return newVault(master)
}
func newVault(master []byte) (*vault, error) {
	if len(master) != 32 {
		return nil, ErrUnavailable
	}
	derive := func(tag string) []byte {
		mac := hmac.New(sha256.New, master)
		mac.Write([]byte("runisle/repository/v1/" + tag))
		return mac.Sum(nil)
	}
	key := derive("seal")
	defer clear(key)
	block, e := aes.NewCipher(key)
	if e != nil {
		return nil, e
	}
	seal, e := cipher.NewGCMWithRandomNonce(block)
	if e != nil {
		return nil, e
	}
	return &vault{seal, derive("idempotency")}, nil
}

func validIdentity(id Identity) bool {
	return id.Target.Valid() && id.User != "" && id.Tenant != "" && id.Project != "" && id.Access != "" && id.Revision > 0 && (id.Kind == "ssh_password" || id.Kind == "ssh_private_key")
}
func (v *vault) protect(ctx context.Context, id Identity, raw []byte) ([]byte, error) {
	if !validIdentity(id) || !ValidInput(id.Kind, string(raw)) {
		return nil, ErrInput
	}
	if id.Kind == "ssh_private_key" {
		if raw[len(raw)-1] != '\n' {
			raw = append(raw, '\n')
			defer clear(raw)
		}
		// ssh-keygen verifies the encoding and rejects passphrase-protected material.
		if e := checkPrivateKey(ctx, raw); e != nil {
			return nil, e
		}
	}
	aad, e := json.Marshal(id)
	if e != nil {
		return nil, ErrInput
	}
	return v.seal.Seal(nil, nil, raw, aad), nil
}
func (v *vault) reveal(id Identity, blob []byte) ([]byte, error) {
	if !validIdentity(id) {
		return nil, ErrInput
	}
	aad, e := json.Marshal(id)
	if e != nil {
		return nil, ErrInput
	}
	raw, e := v.seal.Open(nil, nil, blob, aad)
	if e != nil {
		return nil, ErrInput
	}
	return raw, nil
}
func checkPrivateKey(ctx context.Context, raw []byte) error {
	ctx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	d, e := os.MkdirTemp("", "key-")
	if e != nil {
		return ErrUnavailable
	}
	defer os.RemoveAll(d)
	path := filepath.Join(d, "input")
	if e = os.WriteFile(path, raw, 0600); e != nil {
		return ErrUnavailable
	}
	cmd := exec.CommandContext(ctx, "/usr/bin/ssh-keygen", "-y", "-P", "", "-f", path)
	cmd.Dir = d
	cmd.Env = []string{"HOME=" + d, "PATH=/usr/bin:/bin", "LC_ALL=C"}
	if cmd.Run() != nil {
		return ErrInput
	}
	return nil
}
