package platform

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net"
	"strings"
	"time"

	"runisle/internal/guestpreview"
	"runisle/internal/runtime"
)

const (
	previewReadMax  = 4096
	previewReplyMax = guestpreview.MaxPageBytes*4/3 + 1024
)

type previewChannel struct {
	socket, keyPath string
	key             [32]byte
}
type previewReply struct {
	Page    guestpreview.Page
	Problem string
}

func loadPreviewKey(path string) ([32]byte, error) {
	var key [32]byte
	text, err := readRepositorySecretFile(path, 65)
	text = strings.TrimSuffix(text, "\n")
	if err != nil || len(text) != 64 {
		return key, errPreviewPath
	}
	if _, err = hex.Decode(key[:], []byte(text)); err != nil || key == [32]byte{} {
		return [32]byte{}, errPreviewPath
	}
	return key, nil
}

func (p *previewChannel) current() bool {
	key, err := loadPreviewKey(p.keyPath)
	return err == nil && hmac.Equal(key[:], p.key[:])
}

// Use a fresh worker challenge for each connection and direction-specific
// keys. A frame from another socket, either role or another request cannot
// be replayed. Encrypt both directions, including Guest response bytes.
func (p *previewChannel) cipher(challenge [32]byte, direction string) (cipher.AEAD, error) {
	m := hmac.New(sha256.New, p.key[:])
	m.Write([]byte("runisle/preview/v1/" + direction + "\x00"))
	m.Write(challenge[:])
	block, err := aes.NewCipher(m.Sum(nil))
	if err != nil {
		return nil, err
	}
	return cipher.NewGCMWithRandomNonce(block)
}

func sendPreview(w io.Writer, a cipher.AEAD, value any, max int, aad []byte) ([32]byte, error) {
	var empty [32]byte
	plain, err := json.Marshal(value)
	if err != nil || len(plain) > max {
		return empty, errPreviewPath
	}
	packet := a.Seal(nil, nil, plain, aad)
	if err := binary.Write(w, binary.BigEndian, uint32(len(packet))); err != nil {
		return empty, err
	}
	n, err := w.Write(packet)
	if err != nil || n != len(packet) {
		return empty, errPreviewPath
	}
	return sha256.Sum256(packet), nil
}

func receivePreview(r io.Reader, a cipher.AEAD, value any, max int, aad []byte) ([32]byte, error) {
	var n uint32
	var empty [32]byte
	if binary.Read(r, binary.BigEndian, &n) != nil || n <= uint32(a.Overhead()) || n > uint32(max+a.Overhead()) {
		return empty, errPreviewPath
	}
	packet := make([]byte, n)
	if _, err := io.ReadFull(r, packet); err != nil {
		return empty, err
	}
	plain, err := a.Open(nil, nil, packet, aad)
	if err != nil || json.Unmarshal(plain, value) != nil {
		return empty, errPreviewPath
	}
	return sha256.Sum256(packet), nil
}

func previewUnavailable() error {
	return &runtime.Error{Code: "PREVIEW_AUTH_UNAVAILABLE", Status: 409, Message: "The serving worker or its private traffic permission is unavailable. No sandbox was connected or resumed."}
}

func (p *previewChannel) read(ctx context.Context, r previewRead) (guestpreview.Page, error) {
	var empty guestpreview.Page
	if !r.valid(time.Now()) || !p.current() {
		return empty, previewUnavailable()
	}
	conn, err := dialPreviewOwner(ctx, p.socket)
	if err != nil {
		return empty, previewUnavailable()
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	var challenge [32]byte
	if conn.SetDeadline(time.UnixMilli(r.Until)) != nil {
		return empty, previewUnavailable()
	}
	if _, err = io.ReadFull(conn, challenge[:]); err != nil {
		return empty, previewUnavailable()
	}
	tx, err := p.cipher(challenge, "api")
	if err != nil {
		return empty, previewUnavailable()
	}
	digest, err := sendPreview(conn, tx, r, previewReadMax, nil)
	if err != nil {
		return empty, previewUnavailable()
	}
	rx, err := p.cipher(challenge, "worker")
	if err != nil {
		return empty, previewUnavailable()
	}
	var reply previewReply
	if _, err = receivePreview(conn, rx, &reply, previewReplyMax, digest[:]); err != nil || ctx.Err() != nil || !r.valid(time.Now()) || !p.current() {
		return empty, previewUnavailable()
	}
	switch reply.Problem {
	case "":
		if reply.Page.Valid() {
			return reply.Page, nil
		}
	case "PREVIEW_UNAVAILABLE", "PREVIEW_EXECUTION_REQUIRED", "NETWORK_UNVERIFIED":
		return empty, &runtime.Error{Code: reply.Problem, Status: 409, Message: "The selected Guest application could not be verified."}
	}
	return empty, previewUnavailable()
}

func (p *previewChannel) serve(ctx context.Context, conn net.Conn, handler func(context.Context, previewRead) (guestpreview.Page, error)) {
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()
	if conn.SetDeadline(time.Now().Add(5*time.Second)) != nil || !p.current() {
		return
	}
	var challenge [32]byte
	rand.Read(challenge[:])
	if n, err := conn.Write(challenge[:]); err != nil || n != len(challenge) {
		return
	}
	rx, err := p.cipher(challenge, "api")
	if err != nil {
		return
	}
	var r previewRead
	digest, err := receivePreview(conn, rx, &r, previewReadMax, nil)
	if err != nil || !r.valid(time.Now()) || !p.current() {
		return
	}
	grant, cancel := context.WithDeadline(ctx, time.UnixMilli(r.Until))
	defer cancel()
	page, err := handler(grant, r)
	if grant.Err() != nil || !r.valid(time.Now()) || !p.current() {
		return
	}
	reply := previewReply{Problem: "PREVIEW_AUTH_UNAVAILABLE"}
	if err == nil && page.Valid() {
		reply = previewReply{Page: page}
	} else {
		var upstream *runtime.Error
		if errors.As(err, &upstream) {
			switch upstream.Code {
			case "PREVIEW_UNAVAILABLE", "PREVIEW_EXECUTION_REQUIRED", "NETWORK_UNVERIFIED":
				reply.Problem = upstream.Code
			}
		}
	}
	tx, err := p.cipher(challenge, "worker")
	if err != nil {
		return
	}
	_, _ = sendPreview(conn, tx, reply, previewReplyMax, digest[:])
}

func (*Service) ConfigurePreviewChannel(context.Context, string, bool) (func(), error) {
	return nil, GuestIngressDisabled()
}
