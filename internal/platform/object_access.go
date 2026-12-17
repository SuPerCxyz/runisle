package platform

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"regexp"
)

const MaxObjectSize = 8 << 20

var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)
var pendingObjectID = regexp.MustCompile(`^pending_[a-z0-9]+$`)
var errObjectUnavailable = errors.New("stored object is missing or corrupt")
var errObjectCorrupt = fmt.Errorf("%w: content differs", errObjectUnavailable)

type ObjectRef struct {
	SHA256 string `json:"sha256"`
	Size   int64  `json:"size"`
}

func (r ObjectRef) valid() bool {
	return digestPattern.MatchString(r.SHA256) && r.Size >= 0 && r.Size <= MaxObjectSize
}

// 业务只使用租户和单个逻辑名称。内容、待提交上传和短期 Guest 导出
// 的名称互斥；后端不能将租户名或调用者输入解释为路径。
type objectKey struct {
	tenant, name string
}

// create 独占新名称，Close 成功才表示写完；publish 原子安装已核对的
// 暂存内容，成功时不再保留暂存名。remove 仅清理未登记或过期的对象。
// reclaim 对已登记对象必须绑定同一版本执行 verify 和条件删除；仅在
// 物理对象已不存在时可免验重试。授权、引用和串行化由上层事务负责。
type objectBackend interface {
	available(context.Context) bool
	open(context.Context, objectKey, ObjectRef) (io.ReadCloser, error)
	create(context.Context, objectKey) (io.WriteCloser, error)
	publish(context.Context, objectKey, ObjectRef) error
	remove(context.Context, objectKey) error
	reclaim(ctx context.Context, key objectKey, verify func() error) error
	close() error
}

// Artifact streams use their own naming and size budget, separate from the
// 8 MiB content object limit enforced by ObjectRef.valid.
type artifactRangeBackend interface {
	openRange(ctx context.Context, key objectKey, size, offset, length int64) (io.ReadCloser, error)
}

// 临时归档仅在一次操作内使用，独立于持久对象命名空间。
type archiveScratch interface {
	io.Reader
	io.ReaderAt
	io.Seeker
	io.Writer
	io.Closer
}

type objectAccess struct {
	backend objectBackend
	scratch func(context.Context, string, string) (archiveScratch, error)
	checks  chan struct{}
}

func newObjectAccess(backend objectBackend, scratch func(context.Context, string, string) (archiveScratch, error)) *objectAccess {
	return &objectAccess{backend: backend, scratch: scratch, checks: make(chan struct{}, 2)}
}

func (s *Service) objectStore() (*objectAccess, error) {
	if s.objects == nil {
		return nil, Unsupported("Persistent object storage is not configured.")
	}
	return s.objects, nil
}

type contextReader struct {
	ctx context.Context
	io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.Reader.Read(p)
}

// 仅传递预计的字节数，额外读一字节会同时发现超长和结尾处的传输失败。
func copyObject(ctx context.Context, obj ObjectRef, data io.Reader, target io.Writer) error {
	if !obj.valid() {
		return errObjectUnavailable
	}
	digest := sha256.New()
	src := contextReader{ctx, data}
	written, err := io.Copy(io.MultiWriter(target, digest), io.LimitReader(src, obj.Size))
	if err != nil {
		return err
	}
	var extra [1]byte
	n, err := io.ReadFull(src, extra[:])
	if err != nil && err != io.EOF {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if n != 0 || written != obj.Size || hex.EncodeToString(digest.Sum(nil)) != obj.SHA256 {
		return errObjectCorrupt
	}
	return nil
}

func verifyUpload(ctx context.Context, obj ObjectRef, data io.Reader, target io.Writer) error {
	err := copyObject(ctx, obj, data, target)
	if err == errObjectCorrupt || err == errObjectUnavailable {
		return Invalid("Content size or SHA-256 did not match the upload plan.")
	}
	return err
}

func (s *objectAccess) read(ctx context.Context, key objectKey, obj ObjectRef, destination io.Writer) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !ValidID(key.tenant) || !obj.valid() || (key.name != obj.SHA256 && !pendingObjectID.MatchString(key.name) && !exportFileID.MatchString(key.name)) {
		return errObjectUnavailable
	}
	src, err := s.backend.open(ctx, key, obj)
	if err != nil {
		return err
	}
	err = copyObject(ctx, obj, src, destination)
	if closeErr := src.Close(); closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if err != nil {
		return err
	}
	return ctx.Err()
}

func (s *objectAccess) verified(ctx context.Context, tenant string, obj ObjectRef) (bool, error) {
	err := s.read(ctx, objectKey{tenant, obj.SHA256}, obj, io.Discard)
	if err == errObjectUnavailable || err == errObjectCorrupt {
		return false, nil
	}
	return err == nil, err
}

func (s *objectAccess) stage(ctx context.Context, tenant, name string, obj ObjectRef, data io.Reader) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !ValidID(tenant) || !obj.valid() || (!pendingObjectID.MatchString(name) && !exportFileID.MatchString(name)) {
		return Invalid("Invalid object reservation.")
	}
	key := objectKey{tenant, name}
	target, err := s.backend.create(ctx, key)
	if err != nil {
		return err
	}
	err = verifyUpload(ctx, obj, data, target)
	if closeErr := target.Close(); closeErr != nil {
		return errors.Join(err, closeErr)
	}
	if err != nil {
		return err
	}
	if exportFileID.MatchString(name) {
		return s.read(ctx, key, obj, io.Discard)
	}
	return ctx.Err()
}

func (s *objectAccess) publishObject(ctx context.Context, tenant, name string, obj ObjectRef) error {
	if !pendingObjectID.MatchString(name) {
		return Invalid("Invalid object reservation.")
	}
	staged := objectKey{tenant, name}
	if err := s.read(ctx, staged, obj, io.Discard); err != nil {
		return err
	}
	if err := s.backend.publish(ctx, staged, obj); err != nil {
		return err
	}
	// SQL 可见性和实际内容一致后，调用者才能登记项目引用。
	return s.read(ctx, objectKey{tenant, obj.SHA256}, obj, io.Discard)
}

func (s *objectAccess) remove(ctx context.Context, tenant, name string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !ValidID(tenant) || (!pendingObjectID.MatchString(name) && !exportFileID.MatchString(name) && !digestPattern.MatchString(name)) {
		return Invalid("Invalid cleanup object.")
	}
	return s.backend.remove(ctx, objectKey{tenant, name})
}

func (s *objectAccess) reclaim(ctx context.Context, tenant string, ref ObjectRef) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !ValidID(tenant) || !ref.valid() {
		return errObjectUnavailable
	}
	key := objectKey{tenant, ref.SHA256}
	return s.backend.reclaim(ctx, key, func() error { return s.read(ctx, key, ref, io.Discard) })
}

func (s *objectAccess) createArtifact(ctx context.Context, tenant, name string) (io.WriteCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !ValidID(tenant) || !exportFileID.MatchString(name) {
		return nil, Invalid("Invalid artifact object reservation.")
	}
	return s.backend.create(ctx, objectKey{tenant, name})
}

func (s *objectAccess) openArtifactRange(ctx context.Context, tenant, name string, size, offset, length int64) (io.ReadCloser, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if !ValidID(tenant) || !exportFileID.MatchString(name) || size < 0 || size > MaxSandboxArtifactBytes ||
		offset < 0 || length < 0 || offset > size || length > size-offset {
		return nil, errObjectUnavailable
	}
	backend, ok := s.backend.(artifactRangeBackend)
	if !ok {
		return nil, errObjectUnavailable
	}
	return backend.openRange(ctx, objectKey{tenant, name}, size, offset, length)
}

func (s *objectAccess) verifyArtifact(ctx context.Context, tenant, name string, size int64) error {
	reader, err := s.openArtifactRange(ctx, tenant, name, size, 0, 0)
	if err != nil {
		return err
	}
	return reader.Close()
}
