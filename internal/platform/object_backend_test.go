package platform

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"sync"
	"testing"
)

// Two clients can share the protocol state, never a directory or a file.
// The pointer to a committed value is its conditional-delete version.
type memoryObjects struct {
	mu   sync.Mutex
	data map[objectKey]*[]byte
	fail string
}

var errMemoryObject = errors.New("object protocol failure")

type memoryClient struct {
	*memoryObjects
	closed bool
}

func (m *memoryObjects) client() *memoryClient { return &memoryClient{memoryObjects: m} }

func (m *memoryClient) available(ctx context.Context) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return !m.closed && ctx.Err() == nil && m.fail != "health"
}

func (m *memoryClient) close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.closed = true
	if m.fail == "clientClose" {
		return errMemoryObject
	}
	return nil
}

type memoryRead struct {
	io.Reader
	closeErr error
}

func (r memoryRead) Close() error { return r.closeErr }

func (m *memoryClient) openRange(ctx context.Context, key objectKey, size, offset, length int64) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || ctx.Err() != nil || m.fail == "open" {
		return nil, errMemoryObject
	}
	ptr := m.data[key]
	if ptr == nil {
		return nil, errObjectUnavailable
	}
	data := *ptr
	if int64(len(data)) != size || offset < 0 || length < 0 || offset > size || length > size-offset {
		return nil, errObjectUnavailable
	}
	return io.NopCloser(bytes.NewReader(bytes.Clone(data[offset : offset+length]))), nil
}

func (m *memoryClient) open(ctx context.Context, key objectKey, _ ObjectRef) (io.ReadCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || ctx.Err() != nil || m.fail == "open" {
		return nil, errMemoryObject
	}
	ptr := m.data[key]
	if ptr == nil {
		return nil, errObjectUnavailable
	}
	data := *ptr
	var closeErr error
	switch m.fail {
	case "readClose":
		closeErr = errMemoryObject
	case "truncated":
		data = data[:len(data)/2]
	case "extended":
		data = append(bytes.Clone(data), 'x')
	case "bitrot":
		data = make([]byte, len(data))
	}
	return memoryRead{bytes.NewReader(data), closeErr}, nil
}

type memoryWrite struct {
	client  *memoryClient
	key     objectKey
	content bytes.Buffer
	ctx     context.Context
}

func (w *memoryWrite) Write(p []byte) (int, error) {
	w.client.mu.Lock()
	defer w.client.mu.Unlock()
	if w.client.fail == "write" {
		return 0, errMemoryObject
	}
	if w.client.fail == "shortWrite" {
		return 0, nil
	}
	return w.content.Write(p)
}

func (w *memoryWrite) Close() error {
	m := w.client
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || w.ctx.Err() != nil || m.fail == "writeClose" {
		return errMemoryObject
	}
	if ptr, ok := m.data[w.key]; !ok || ptr != nil {
		return errMemoryObject
	}
	v := bytes.Clone(w.content.Bytes())
	if m.fail == "stageCorrupt" {
		v = append(v, 'x')
	}
	m.data[w.key] = &v
	return nil
}

func (m *memoryClient) create(ctx context.Context, key objectKey) (io.WriteCloser, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || ctx.Err() != nil || m.fail == "create" {
		return nil, errMemoryObject
	}
	if _, ok := m.data[key]; ok {
		return nil, errMemoryObject
	}
	if m.data == nil {
		m.data = make(map[objectKey]*[]byte)
	}
	m.data[key] = nil
	return &memoryWrite{client: m, key: key, ctx: ctx}, nil
}

func (m *memoryClient) publish(ctx context.Context, key objectKey, ref ObjectRef) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	ptr := m.data[key]
	if m.closed || ctx.Err() != nil || ptr == nil || m.fail == "publish" {
		return errMemoryObject
	}
	if m.fail == "finalCorrupt" {
		v := append(bytes.Clone(*ptr), 'x')
		ptr = &v
	}
	m.data[objectKey{key.tenant, ref.SHA256}] = ptr
	delete(m.data, key)
	if m.fail == "receipt" {
		return errMemoryObject
	}
	return nil
}

func (m *memoryClient) remove(ctx context.Context, key objectKey) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || ctx.Err() != nil || m.fail == "remove" {
		return errMemoryObject
	}
	delete(m.data, key)
	return nil
}

func (m *memoryClient) reclaim(ctx context.Context, key objectKey, verify func() error) error {
	m.mu.Lock()
	ptr := m.data[key]
	m.mu.Unlock()
	if ptr == nil {
		return nil
	}
	if err := verify(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed || ctx.Err() != nil || m.data[key] != ptr || m.fail == "remove" {
		return errMemoryObject
	}
	delete(m.data, key)
	return nil
}

func objectTestRef(b []byte) ObjectRef {
	d := sha256.Sum256(b)
	return ObjectRef{hex.EncodeToString(d[:]), int64(len(b))}
}

func TestObjectProtocol(t *testing.T) {
	ctx := t.Context()
	shared := &memoryObjects{}
	a, b := newObjectAccess(shared.client(), nil), newObjectAccess(shared.client(), nil)
	payload := []byte("same object")
	ref := objectTestRef(payload)
	pending := NewID("pending")
	export := NewID("guest-export")
	for _, key := range []objectKey{{"../tenant", pending}, {"tenant", "../object"}, {"tenant", ref.SHA256}, {"tenant", "archive_stage"}} {
		if a.stage(ctx, key.tenant, key.name, ref, bytes.NewReader(payload)) == nil {
			t.Fatal("invalid namespace accepted")
		}
	}
	if len(shared.data) != 0 {
		t.Fatal("invalid key reached backend")
	}
	for _, tenant := range []string{"tenant", "other"} {
		if ok, err := b.verified(ctx, tenant, ref); ok || err != nil {
			t.Fatal("cross-tenant reuse")
		}
		if err := a.stage(ctx, tenant, pending, ref, bytes.NewReader(payload)); err != nil {
			t.Fatal(err)
		}
		if err := a.stage(ctx, tenant, export, ref, bytes.NewReader(payload)); err != nil {
			t.Fatal(err)
		}
		if err := a.stage(ctx, tenant, pending, ref, bytes.NewReader(payload)); err == nil {
			t.Fatal("stage overwritten")
		}
		if ok, err := b.verified(ctx, tenant, ref); ok || err != nil {
			t.Fatal("named export or pending upload was readable")
		}
		if a.publishObject(ctx, tenant, export, ref) == nil {
			t.Fatal("guest export promoted to a digest")
		}
		if err := a.publishObject(ctx, tenant, pending, ref); err != nil {
			t.Fatal(err)
		}
		if ok, err := b.verified(ctx, tenant, ref); !ok || err != nil {
			t.Fatal("second client could not read")
		}
		if shared.data[objectKey{tenant, pending}] != nil {
			t.Fatal("pending bytes leaked")
		}
	}
	for _, mode := range []string{"truncated", "bitrot", "extended", "open", "readClose", "remove"} {
		shared.fail = mode
		ok, err := b.verified(ctx, "tenant", ref)
		if mode != "remove" && (ok || (err != nil) != (mode == "open" || mode == "readClose")) {
			t.Fatalf("%s accepted or storage failure misclassified", mode)
		}
		if b.reclaim(ctx, "tenant", ref) == nil {
			t.Fatal("unsafe reclaim", mode)
		}
	}
	shared.fail = ""
	key := objectKey{"tenant", ref.SHA256}
	if b.backend.reclaim(ctx, key, func() error {
		if err := a.stage(ctx, "tenant", pending, ref, bytes.NewReader(payload)); err != nil {
			return err
		}
		return a.publishObject(ctx, "tenant", pending, ref)
	}) == nil {
		t.Fatal("replacement removed")
	}
	if ok, err := b.verified(ctx, "tenant", ref); !ok || err != nil {
		t.Fatal("existing object lost")
	}
	for range 2 {
		if err := b.reclaim(ctx, "tenant", ref); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := b.verified(ctx, "other", ref); !ok || err != nil {
		t.Fatal("another tenant's content was lost")
	}
	if err := b.remove(ctx, "tenant", export); err != nil {
		t.Fatal(err)
	}
	if err := a.read(ctx, objectKey{"other", export}, ref, io.Discard); err != nil {
		t.Fatal("another export lost", err)
	}
	shared.fail = "clientClose"
	if err := a.backend.close(); err == nil || a.backend.available(ctx) || !b.backend.available(ctx) {
		t.Fatal("close failure or client isolation")
	}
}

func TestObjectProtocolFailures(t *testing.T) {
	ctx := t.Context()
	data := []byte("writer")
	ref := objectTestRef(data)
	for _, mode := range []string{"create", "write", "shortWrite", "writeClose", "stageCorrupt", "finalCorrupt", "publish", "receipt"} {
		backend := &memoryObjects{fail: mode}
		s := newObjectAccess(backend.client(), nil)
		pending := NewID("pending")
		err := s.stage(ctx, "tenant", pending, ref, bytes.NewReader(data))
		if err == nil {
			err = s.publishObject(ctx, "tenant", pending, ref)
		}
		if err == nil {
			t.Fatal("unexpected publish", mode)
		}
	}
	backend := &memoryObjects{}
	s := newObjectAccess(backend.client(), nil)
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.stage(cancelled, "tenant", NewID("pending"), ref, bytes.NewReader(data)); !errors.Is(err, context.Canceled) || len(backend.data) != 0 {
		t.Fatal("canceled write was accepted")
	}
	for _, bytesIn := range [][]byte{data[:1], append(bytes.Clone(data), 'x'), []byte("writes")} {
		if s.stage(ctx, "tenant", NewID("pending"), ref, bytes.NewReader(bytesIn)) == nil {
			t.Fatal("invalid body accepted")
		}
	}
}
