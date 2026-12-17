package platform

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"runisle/internal/guestpreview"
	"runisle/internal/runtime"
)

func authorizedRead() previewRead {
	now := time.Now().UnixMilli()
	return previewRead{Tenant: "tenant", User: "user", Key: "key", Project: "project", Sandbox: "sandbox", Instance: "instance", Incarnation: "inc",
		Ref: runtime.Ref{ID: "provider", CreationKey: "owner"}, Generation: 1, Ownership: 1, Mapping: "port_1",
		Request: guestpreview.Request{Path: "/index.html", Port: 8000, Execution: "exec_a"}, Issued: now, Until: now + 4000}
}

func TestPreviewChannelFrames(t *testing.T) {
	p := &previewChannel{key: [32]byte{1}}
	r := authorizedRead()
	now := time.Now()
	if !r.valid(now) || r.valid(now.Add(time.Minute)) || r.valid(now.Add(-time.Minute)) {
		t.Fatal("time window")
	}
	r.Until = r.Issued + 5001
	if r.valid(now) {
		t.Fatal("excessive delegation TTL")
	}
	r = authorizedRead()
	challenge := [32]byte{2}
	tx, err := p.cipher(challenge, "api")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	digest, err := sendPreview(&buf, tx, r, previewReadMax, nil)
	if err != nil || bytes.Contains(buf.Bytes(), []byte("provider")) {
		t.Fatal("unprotected request")
	}
	var decoded previewRead
	if _, err := receivePreview(bytes.NewReader(buf.Bytes()), tx, &decoded, previewReadMax, nil); err != nil || decoded != r {
		t.Fatal("lost delegation")
	}
	for _, name := range []string{"replay", "forgery", "wrong key", "wrong direction", "too long", "incomplete"} {
		t.Run(name, func(t *testing.T) {
			receiver := *p
			nonce, label, packet := challenge, "api", bytes.Clone(buf.Bytes())
			switch name {
			case "replay":
				nonce[0]++
			case "forgery":
				packet[len(packet)-1] ^= 1
			case "wrong key":
				receiver.key[1]++
			case "wrong direction":
				label = "worker"
			case "too long":
				binary.BigEndian.PutUint32(packet, 1<<30)
			case "incomplete":
				packet = packet[:len(packet)-1]
			}
			rx, _ := receiver.cipher(nonce, label)
			var got previewRead
			if _, err := receivePreview(bytes.NewReader(packet), rx, &got, previewReadMax, nil); err == nil {
				t.Fatal("accepted unauthenticated message")
			}
		})
	}
	reply, _ := p.cipher(challenge, "worker")
	buf.Reset()
	page := guestpreview.Page{Body: bytes.Repeat([]byte{'x'}, guestpreview.MaxPageBytes), Type: "text/plain"}
	if _, err := sendPreview(&buf, reply, previewReply{Page: page}, previewReplyMax, digest[:]); err != nil {
		t.Fatal(err)
	}
	var out previewReply
	if _, err := receivePreview(bytes.NewReader(buf.Bytes()), reply, &out, previewReplyMax, digest[:]); err != nil || !out.Page.Valid() {
		t.Fatal("maximum allowed page rejected")
	}
	digest[0] ^= 1
	if _, err := receivePreview(bytes.NewReader(buf.Bytes()), reply, &out, previewReplyMax, digest[:]); err == nil {
		t.Fatal("accepted response for another request")
	}
}

func TestPreviewUnixBoundary(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("requires the non-root service account")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	root := t.TempDir()
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "delegation")
	if err := os.WriteFile(file, []byte(strings.Repeat("01", 32)), 0600); err != nil {
		t.Fatal(err)
	}
	key, err := loadPreviewKey(file)
	if err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(root, "alias")
	if err := os.Link(file, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := loadPreviewKey(file); err == nil {
		t.Fatal("accepted linked key")
	}
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0750); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "owner.sock")
	if _, err := ListenPreview(path); err == nil {
		t.Fatal("accepted shared directory")
	}
	if err := os.Chmod(root, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(file, path); err != nil {
		t.Fatal(err)
	}
	if _, err := ListenPreview(path); err == nil {
		t.Fatal("replaced untrusted file")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	l, err := ListenPreview(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	if _, err := ListenPreview(path); err == nil {
		t.Fatal("two owner listeners")
	}
	ch := &previewChannel{socket: path, keyPath: file, key: key}
	fake := *ch
	fake.key[0] ^= 1
	fake.keyPath += ".other"
	if err := os.WriteFile(fake.keyPath, []byte(hex.EncodeToString(fake.key[:])), 0600); err != nil || !fake.current() {
		t.Fatal("alternate key fixture unavailable")
	}
	errc := make(chan error, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			errc <- err
			return
		}
		fake.serve(ctx, c, func(context.Context, previewRead) (guestpreview.Page, error) {
			t.Error("an untrusted peer read the request")
			return guestpreview.Page{}, Forbidden()
		})
		errc <- nil
	}()
	if _, err = ch.read(ctx, authorizedRead()); err == nil {
		t.Fatal("accepted same-uid peer without signed authority")
	}
	if err = <-errc; err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path, path+".old"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := dialPreviewOwner(ctx, path); err == nil {
		t.Fatal("dialed substitute file")
	}
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "replacement" {
		t.Fatal("listener unlinked a replacement")
	}
}
