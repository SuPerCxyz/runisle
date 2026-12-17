package platform

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

func privateVMDir(path string) error {
	if err := os.Mkdir(path, 0700); err != nil && !os.IsExist(err) {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode().Perm() != 0700 || owner.Uid != uint32(os.Geteuid()) {
		return errors.New("image staging must be a private service directory")
	}
	return nil
}

func (s *Service) ConfigureVMStore(ctx context.Context, path string) error {
	if path == "" {
		return nil
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return errors.New("invalid image store directory")
	}
	if err := privateVMDir(path); err != nil {
		return err
	}
	actual, err := filepath.EvalSymlinks(path)
	if err != nil || actual != path {
		return errors.New("image store must not use symbolic links")
	}
	s.vmStore = path
	return s.syncVMImages(ctx)
}

func (s *Service) staging(tenant, id string) string { return filepath.Join(s.vmStore, tenant, id) }

// The worker checks two more copies plus 1 GiB after the upload and the
// Host always retains its own floor. The import reservation includes the staged input too.
func vmUploadBudget(available, pending int64) int64 {
	return max(0, available-pending-(1<<30)-vmHostDiskFloor-1)
}

func (s *Service) reserveVM(ctx context.Context, tx pgx.Tx, tenant string, size int64) error {
	if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(8120623355)"); err != nil {
		return err
	}
	_, available, err := s.vmBudget(ctx, tx, tenant)
	if err != nil {
		return err
	}
	if size > available {
		return conflicts("QUOTA_EXCEEDED", "The requested image exceeds local storage reservations.")
	}
	return nil
}
func (s *Service) vmBudget(ctx context.Context, tx pgx.Tx, tenant string) (int64, int64, error) {
	var used, pending int64
	if err := tx.QueryRow(ctx, `SELECT COALESCE(sum(reservation) FILTER(WHERE tenant_id=$1),0),COALESCE(sum(reservation) FILTER (WHERE receipt IS NULL),0) FROM vm_image_revisions`, tenant).Scan(&used, &pending); err != nil {
		return 0, 0, err
	}
	var fs syscall.Statfs_t
	if err := syscall.Statfs(s.vmStore, &fs); err != nil {
		return 0, 0, err
	}
	remaining := max(int64(0), vmTenantQuota-used)
	free := vmUploadBudget(int64(fs.Bavail)*fs.Bsize, pending)
	return remaining, max(int64(0), min(remaining, free)), nil
}
func newVMPart(file VMFile) VMPart {
	p := VMPart{VMFile: file, Chunks: map[string]string{}, Missing: []int{}}
	for i := 0; int64(i)*VMChunkSize < file.Size; i++ {
		p.Missing = append(p.Missing, i)
	}
	return p
}
func validVMFile(f VMFile, maxSize int64) bool {
	return vmPackageName.MatchString(f.Name) && f.Size > 0 && f.Size <= maxSize && (f.Digest == "" || digestPattern.MatchString(f.Digest))
}
func (vm *VMCreate) validate(kind string) error {
	if err := vm.VMAttributes.validate(); err != nil {
		return err
	}
	if err := vm.VMDeclarations.merge(VMDeclarations{}); err != nil {
		return err
	}
	if !validName(vm.Name, 128) || strings.ContainsAny(vm.Name, "\r\n") || vm.ImageID != "" && !ValidID(vm.ImageID) || vm.Instance != "" && !ValidID(vm.Instance) {
		return Invalid("Invalid name, image or runtime.")
	}
	if vm.AutoCleanup && kind != "base" {
		return Invalid("Automatic cleanup is only available for base image imports.")
	}
	if kind == "base" {
		if vm.KernelRevision != "" && (!ValidID(vm.KernelRevision) || vm.Kernel != nil) {
			return Invalid("Select only one kernel source.")
		}
		if vm.Kernel != nil && (vm.Kernel.Name != "vmlinux" || !validVMFile(*vm.Kernel, VMKernelMax) || vm.Kernel.Size < VMKernelMin) {
			return Invalid("A compatible vmlinux between 1 and 128 MiB is required.")
		}
		if vm.Source == nil || !validVMFile(*vm.Source, vmImageLimit) || vm.Source.Name != "root.ext4" || vm.Source.Size%512 != 0 || vm.Source.Size < 16<<20 || vm.Parent != "" || len(vm.Packages) > 0 || vm.Script != "" {
			return Invalid("A raw ext4 system disk between 16 MiB and 8 GiB is required.")
		}
		if vm.Minimum != nil && (*vm.Minimum < 16<<20 || *vm.Minimum > vm.Source.Size) {
			return Invalid("The minimum root size must be between 16 MiB and the uploaded file size.")
		}
	} else {
		if vm.KernelRevision != "" || vm.Minimum != nil || kind != "custom" || vm.Kernel != nil || vm.Source != nil || !ValidID(vm.Parent) || len(vm.Packages) > 8 || !validName(vm.Script, 16384) || len(vm.Script) > 16384 {
			return Invalid("Provide a published base, offline packages and a bounded initialization script.")
		}
		names := map[string]bool{}
		for _, p := range vm.Packages {
			if !validVMFile(p, 64<<20) || names[p.Name] {
				return Invalid("Invalid or duplicate package.")
			}
			names[p.Name] = true
		}
	}
	return nil
}

func baseVM(ctx context.Context, tx pgx.Tx, tenant, id string) (vmRow, error) {
	parent, err := readVM(ctx, tx, tenant, id, " FOR SHARE")
	if err != nil {
		return parent, err
	}
	if parent.Kind != "base" || parent.State != "published" || !parent.verified() {
		return parent, conflicts("IMAGE_UNVERIFIED", "An active verified administrator base revision is required.")
	}
	return parent, nil
}

func (s *Service) CreateVMImage(ctx context.Context, cmd Command, kind string, in VMCreate) (VMImage, error) {
	if kind == "custom" && cmd.Console || kind == "base" && cmd.Actor.Role != "admin" {
		return VMImage{}, Forbidden()
	}
	if err := in.validate(kind); err != nil {
		return VMImage{}, err
	}
	auth := sessionWriter
	if kind == "base" {
		auth = requireAdmin
	}
	script := in.Script
	in.Script = ""
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(script)))
	return mutate(ctx, s, cmd, "vm.image.create."+kind, []any{in, digest}, auth, func(tx pgx.Tx, a Actor) (VMImage, error) {
		if err := vmLock(ctx, tx, a.TenantID); err != nil {
			return VMImage{}, err
		}
		v := vmRow{VMImage: VMImage{ID: NewID("vmimg"), Kind: kind, ImageID: in.ImageID, Revision: 1, VMAttributes: in.VMAttributes, Name: in.Name, Owner: a.UserID, Parent: in.Parent, State: "uploading", Tools: []VMTool{}, Packages: []VMPart{}, AutoCleanup: kind == "base" && in.AutoCleanup}, tenant: a.TenantID, actor: a}
		if v.ImageID == "" {
			v.ImageID = NewID("vmseries")
		} else {
			prior, err := scanVM(tx.QueryRow(ctx, "SELECT "+vmFields+" FROM vm_image_revisions WHERE tenant_id=$1 AND image_id=$2 ORDER BY revision DESC LIMIT 1 FOR SHARE", a.TenantID, in.ImageID))
			if err != nil {
				return VMImage{}, err
			}
			if prior.Kind != kind || !prior.canManage(a) || kind == "custom" && prior.Owner != a.UserID {
				return VMImage{}, Forbidden()
			}
			v.Revision = prior.Revision + 1
		}
		if in.Source != nil {
			p := newVMPart(*in.Source)
			v.Source = &p
			v.Minimum = p.Size
			if in.Minimum != nil {
				v.Minimum = *in.Minimum
			}
			v.KernelSource = "platform"
			if in.Kernel != nil {
				k := newVMPart(*in.Kernel)
				v.Kernel = &k
				v.KernelSource = "uploaded"
				v.KernelSize = k.Size
			} else if in.KernelRevision != "" {
				v.KernelSource, v.KernelRevision, v.Instance = "reused", in.KernelRevision, in.Instance
				if err := v.checkKernelSource(ctx, tx, true); err != nil {
					return VMImage{}, err
				}
				in.Instance = v.Instance
			}
			v.reservation = 3 * (p.Size + v.KernelSize)
		} else {
			parent, err := baseVM(ctx, tx, a.TenantID, v.Parent)
			if err != nil {
				return VMImage{}, err
			}
			if in.Instance != "" && in.Instance != parent.Instance {
				return VMImage{}, Invalid("The base is pinned to another host.")
			}
			in.Instance = parent.Instance
			v.KernelRevision = parent.KernelRevision
			v.KernelSource, v.KernelSize, v.KernelSHA = parent.KernelSource, parent.KernelSize, parent.receipt.KernelSHA256
			// The immutable base is already charged. A derived image has no
			// incoming disk: only the prepared and sealed copies coexist.
			v.reservation = 2 * (parent.Size + v.KernelSize)
			for _, f := range in.Packages {
				v.Packages = append(v.Packages, newVMPart(f))
				v.reservation += f.Size
			}
		}
		cfg, err := s.vmRuntime(a.TenantID, in.Instance)
		if err != nil {
			return VMImage{}, err
		}
		v.Instance = cfg.InstanceID
		if err = s.reserveVM(ctx, tx, a.TenantID, v.reservation); err != nil {
			return VMImage{}, err
		}
		if err = tx.QueryRow(ctx, `INSERT INTO vm_image_revisions(tenant_id,id,image_id,revision,kind,owner_id,actor_id,key_id,parent_id,state,document,reservation,expires_at,script_sha256)
   VALUES($1,$2,$3,$4,$5,$6,$6,$7,NULLIF($8,''),'uploading',$9,$10,now()+interval '24 hours',$11)
   RETURNING created_at,updated_at,version,expires_at`, a.TenantID, v.ID, v.ImageID, v.Revision, kind, a.UserID, a.KeyID, v.Parent, vmDocument{VMImage: v.VMImage, KernelBuild: v.kernelBuild}, v.reservation, digest).Scan(&v.CreatedAt, &v.UpdatedAt, &v.Version, &v.ExpiresAt); err != nil {
			return VMImage{}, err
		}
		if err := v.setup(s, script); err != nil {
			return VMImage{}, err
		}
		return v.view(a), audit(ctx, tx, cmd, "vm.image.create", v.ID, v.State)
	})
}

func (v vmRow) setup(s *Service, script string) error {
	dir := s.staging(v.tenant, v.ID)
	if err := privateVMDir(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	if script == "" {
		return nil
	}
	if err := os.Mkdir(filepath.Join(dir, "packages"), 0700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "init"), []byte(script), 0600)
}

func (v *vmRow) part(part string) (*VMPart, string) {
	if v.Kernel != nil && part == "kernel" {
		return v.Kernel, "vmlinux"
	}
	if v.Source != nil && part == "root" {
		return v.Source, "root.ext4"
	}
	i, err := strconv.Atoi(part)
	if err != nil || i < 0 || i >= len(v.Packages) || strconv.Itoa(i) != part {
		return nil, ""
	}
	return &v.Packages[i], filepath.Join("packages", v.Packages[i].Name)
}

func (s *Service) WriteVMChunk(ctx context.Context, cmd Command, id, part string, index int, digest string, data []byte) (VMImage, error) {
	if index < 0 || index >= vmImageLimit/VMChunkSize || len(data) == 0 || len(data) > VMChunkSize || !digestPattern.MatchString(digest) {
		return VMImage{}, Invalid("A valid chunk and SHA-256 are required.")
	}
	if fmt.Sprintf("%x", sha256.Sum256(data)) != digest {
		return VMImage{}, conflicts("DIGEST_MISMATCH", "Chunk SHA-256 mismatch.")
	}
	var out VMImage
	err := s.transaction(ctx, func(tx pgx.Tx) error {
		a, err := currentActor(ctx, tx, cmd.Actor)
		if err != nil {
			return err
		}
		v, err := readVM(ctx, tx, a.TenantID, id, " FOR UPDATE")
		if err != nil {
			return err
		}
		if !v.canManage(a) || cmd.Console && v.Kind == "custom" {
			return Forbidden()
		}
		if v.State != "uploading" || v.ExpiresAt == nil || !v.ExpiresAt.After(time.Now()) || s.vmStore == "" {
			return conflicts("INVALID_STATE", "Upload is not active.")
		}
		p, path := v.part(part)
		offset := int64(index) * VMChunkSize
		if p == nil || int64(len(data)) != min(int64(VMChunkSize), p.Size-offset) {
			return Invalid("Unexpected image part, offset or chunk length.")
		}
		k := strconv.Itoa(index)
		if received := p.Chunks[k]; received != "" {
			if received != digest {
				return conflicts("DIGEST_MISMATCH", "Chunk already recorded with another digest.")
			}
			out = v.view(a)
			return nil
		}
		file, err := os.OpenFile(filepath.Join(s.staging(v.tenant, id), path), os.O_WRONLY|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
		if err != nil {
			return err
		}
		_, err = file.WriteAt(data, offset)
		if err == nil {
			err = file.Sync()
		}
		if err = errors.Join(err, file.Close()); err != nil {
			return err
		}
		if p.Chunks == nil {
			p.Chunks = map[string]string{}
		}
		p.Chunks[k] = digest
		p.Missing = slices.DeleteFunc(p.Missing, func(i int) bool { return i == index })
		if err = v.save(ctx, tx); err != nil {
			return err
		}
		out = v.view(a)
		return nil
	})
	return out, err
}

func digestVMPart(ctx context.Context, path string, p *VMPart) error {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if !st.Mode().IsRegular() || st.Size() != p.Size {
		return Invalid("Unexpected staged size.")
	}
	h := sha256.New()
	buf := make([]byte, VMChunkSize)
	for offset := int64(0); offset < p.Size; offset += VMChunkSize {
		if err := ctx.Err(); err != nil {
			return err
		}
		b := buf[:min(int64(len(buf)), p.Size-offset)]
		if _, err := io.ReadFull(f, b); err != nil {
			return err
		}
		if fmt.Sprintf("%x", sha256.Sum256(b)) != p.Chunks[strconv.FormatInt(offset/VMChunkSize, 10)] {
			return conflicts("DIGEST_MISMATCH", "A staged chunk changed.")
		}
		h.Write(b)
	}
	actual := fmt.Sprintf("%x", h.Sum(nil))
	if p.Digest != "" && p.Digest != actual {
		return conflicts("DIGEST_MISMATCH", "Image file SHA-256 mismatch.")
	}
	p.Digest = actual
	return nil
}
