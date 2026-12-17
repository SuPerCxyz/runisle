package runtime

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	goruntime "runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"runisle/internal/guestdebug"
	"runisle/internal/nativeguest"
)

const (
	NativeKind               = "native_firecracker"
	NativeFirecrackerVersion = "v1.16.2"
	nativeVersion            = "runisle-native/1"
)

var (
	nativeID     = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]{0,51}$`)
	nativeDigest = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

type NativeAsset struct {
	Path   string
	SHA256 string
}

// NativeConfig comes from the Host Agent's private deployment configuration.
type NativeConfig struct {
	ImageFactory     *NativeImageConfig `json:",omitempty"`
	Volumes          bool
	Root             string
	Firecracker      NativeAsset
	Jailer           NativeAsset
	Kernel           NativeAsset
	RootFS           NativeAsset
	Scratch          NativeAsset
	MarkerSHA256     string
	ParentCgroup     string
	FirstUID         int
	FirstGID         int
	MaxVMs           int
	MaxCPUCount      int
	MaxMemoryMB      int
	MaxDiskMB        int
	ResidentPause    bool
	GracefulStop     bool
	DebugTools       []string
	DebugCPUMillis   int
	FullSnapshot     bool
	PrivateTestPorts bool
	LimitsFile       string `json:"-"`
}

type Native struct {
	factory     nativeFactory
	volumeMu    sync.Mutex
	cfg         NativeConfig
	lock        *os.File
	build       string
	fingerprint string
	direct      bool

	mu             sync.Mutex
	vms            map[string]*nativeVM
	workspaceEpoch map[nativeWriterKey]int64
	slots          []bool
	stagingBytes   int64
	closing        bool
	snapshotMu     sync.Mutex
}

type nativeVM struct {
	settings         *guestSettings
	image            nativeImage
	disposable       bool
	volumeLock       *os.File
	mu               sync.Mutex
	instance         Instance
	workspace        *NativeWorkspaceOwner
	slot             int
	dir              string
	jail             string
	cgroup           string
	command          *exec.Cmd
	done             chan struct{}
	log              nativeLog
	expiry           *time.Timer
	cleaned          bool
	snapshotting     bool
	capturedSnapshot string
}

func ValidNativeBuildRef(ref string) bool {
	value, prefix := strings.CutPrefix(ref, "sha256:")
	return prefix && nativeDigest.MatchString(value)
}

func NewNative(ctx context.Context, cfg NativeConfig) (*Native, error) {
	return newNative(ctx, cfg, false)
}

func newNative(ctx context.Context, cfg NativeConfig, direct bool) (*Native, error) {
	if cfg.DebugCPUMillis == 0 {
		cfg.DebugCPUMillis = 500
	}
	if cfg.DebugCPUMillis < 10 || cfg.DebugCPUMillis > 1000 || len(cfg.DebugTools) > 2 {
		return nil, errors.New("invalid Native debug CPU quota or tool list")
	}
	for _, adapter := range cfg.DebugTools {
		if adapter != guestdebug.Delve && adapter != guestdebug.Debugpy {
			return nil, errors.New("invalid Native debug adapter")
		}
	}
	if err := applyNativeConfigLimits(&cfg); err != nil {
		return nil, err
	}
	if goruntime.GOARCH != "amd64" || !filepath.IsAbs(cfg.Root) || filepath.Clean(cfg.Root) != cfg.Root ||
		cfg.MaxVMs < 1 || cfg.MaxVMs > NativeMaxGuests || cfg.MaxCPUCount < 1 || cfg.MaxCPUCount > NativeMaxCPUCount ||
		cfg.MaxMemoryMB < NativeMinMemoryMiB || cfg.MaxMemoryMB > NativeMaxMemoryMiB ||
		cfg.MaxDiskMB < NativeMinDiskMiB || cfg.MaxDiskMB > NativeMaxDiskMiB || !nativeDigest.MatchString(cfg.MarkerSHA256) {
		return nil, errors.New("invalid Native host configuration")
	}
	if !direct && (os.Geteuid() != 0 || cfg.FirstUID < 65536 || cfg.FirstGID < 65536 ||
		cfg.FirstUID > 2147483600 || cfg.FirstGID > 2147483600 || !nativeID.MatchString(cfg.ParentCgroup) ||
		filepath.Base(cfg.Firecracker.Path) != "firecracker") {
		return nil, errors.New("Native Host Agent requires the Jailer, a dedicated cgroup and a dedicated UID/GID range")
	}
	assets := []NativeAsset{cfg.Firecracker, cfg.Kernel, cfg.RootFS, cfg.Scratch}
	if !direct {
		assets = append(assets, cfg.Jailer)
	}
	var hashes []string
	for _, asset := range assets {
		if err := copyNativeAsset(ctx, asset, io.Discard); err != nil {
			return nil, err
		}
		hashes = append(hashes, asset.SHA256)
	}
	for _, binary := range []struct {
		asset NativeAsset
		name  string
	}{{cfg.Firecracker, "Firecracker"}, {cfg.Jailer, "Jailer"}} {
		if direct && binary.name == "Jailer" {
			continue
		}
		if !direct {
			if err := trustedNativePath(binary.asset.Path, 0, true); err != nil {
				return nil, err
			}
		}
		out, err := exec.CommandContext(ctx, binary.asset.Path, "--version").Output()
		if err != nil || !strings.HasPrefix(string(out), binary.name+" "+NativeFirecrackerVersion+"\n") {
			return nil, fmt.Errorf("pinned %s version could not be verified", binary.name)
		}
	}
	socketPath := filepath.Join(cfg.Root, "vms", strings.Repeat("a", 52), "v.sock")
	if !direct {
		socketPath = filepath.Join(cfg.Root, "j", "firecracker", strings.Repeat("a", 52), "root", "v.sock")
	}
	if len(socketPath) >= 108 {
		return nil, errors.New("choose a shorter Native state root for Unix sockets")
	}
	if !direct {
		if err := trustedNativePath(filepath.Dir(cfg.Root), 0, false); err != nil {
			return nil, err
		}
	}
	if err := os.Mkdir(cfg.Root, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return nil, err
	}
	st, err := os.Lstat(cfg.Root)
	if err != nil || !st.IsDir() || st.Mode().Perm() != 0700 || st.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return nil, errors.New("Native state root must be private and owned by the Host Agent")
	}
	lock, err := os.OpenFile(filepath.Join(cfg.Root, "owner.lock"), os.O_CREATE|os.O_RDWR|unix.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("another Host Agent owns this Native root")
	}
	build := sha256.Sum256([]byte(strings.Join(append(hashes, cfg.MarkerSHA256), "\x00")))
	hostID, err := nativeHostID(cfg.Root)
	if err != nil {
		lock.Close()
		return nil, err
	}
	identity := sha256.Sum256([]byte(nativeVersion + "\x00" + hostID + "\x00" + cfg.ParentCgroup))
	n := &Native{cfg: cfg, lock: lock, direct: direct, build: "sha256:" + hex.EncodeToString(build[:]),
		fingerprint: hex.EncodeToString(identity[:]), vms: make(map[string]*nativeVM), slots: make([]bool, cfg.MaxVMs)}
	if err := n.loadImages(); err != nil {
		lock.Close()
		return nil, err
	}
	if err := n.initVolumes(); err != nil {
		lock.Close()
		return nil, err
	}
	if err := n.VerifyScope(ctx); err != nil {
		lock.Close()
		return nil, err
	}
	for _, name := range []string{"claims", "vms", "j", "recovery"} {
		if err := os.MkdirAll(filepath.Join(cfg.Root, name), 0700); err != nil {
			lock.Close()
			return nil, err
		}
	}
	if err := syncNativeDirectory(cfg.Root); err != nil {
		lock.Close()
		return nil, err
	}
	if err := n.recoverClaims(ctx); err != nil {
		lock.Close()
		return nil, err
	}
	return n, nil
}

func (n *Native) Kind() string              { return NativeKind }
func (n *Native) Fingerprint() string       { return n.fingerprint }
func (n *Native) BuildRef() string          { return n.build }
func (n *Native) AllowsResidentPause() bool { return n.cfg.ResidentPause }

func (n *Native) VerifyScope(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	fd, err := unix.Open("/dev/kvm", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	version, err := unix.IoctlRetInt(fd, 0xAE00) // KVM_GET_API_VERSION
	if err != nil || version != 12 {
		return errors.New("KVM version 12 could not be confirmed")
	}
	if !n.direct {
		path := filepath.Join("/sys/fs/cgroup", n.cfg.ParentCgroup)
		if err := trustedNativePath(path, 0, false); err != nil {
			return err
		}
		raw, err := os.ReadFile(filepath.Join(path, "cgroup.subtree_control"))
		if err != nil {
			return errors.New("Native Jailer requires a dedicated cgroup v2 parent")
		}
		controllers := " " + strings.Join(strings.Fields(string(raw)), " ") + " "
		for _, name := range []string{"memory", "pids", "cpu"} {
			if !strings.Contains(controllers, " "+name+" ") {
				return errors.New("Native Jailer cgroup parent requires memory, pids and cpu delegation")
			}
		}
	}
	return nil
}

func copyNativeAsset(ctx context.Context, asset NativeAsset, destination io.Writer) error {
	if !filepath.IsAbs(asset.Path) || !nativeDigest.MatchString(asset.SHA256) {
		return errors.New("Native asset requires an absolute path and SHA-256")
	}
	fd, err := unix.Open(asset.Path, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return err
	}
	f := os.NewFile(uintptr(fd), asset.Path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() <= 0 || info.Size() > 16<<30 {
		return errors.New("Native asset is not a bounded regular file")
	}
	h := sha256.New()
	written, err := io.Copy(io.MultiWriter(h, destination), &contextReader{ctx, io.LimitReader(f, info.Size()+1)})
	if err != nil {
		return err
	}
	if written != info.Size() || hex.EncodeToString(h.Sum(nil)) != asset.SHA256 {
		return errors.New("Native asset does not match its pinned SHA-256")
	}
	return nil
}

type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r *contextReader) Read(b []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

func nativeProblem(code, message string, status int) *Error {
	return &Error{Code: code, Message: message, Status: status}
}

func nativeUnknown() *Error {
	return &Error{Code: "PROVIDER_OUTCOME_UNKNOWN", Message: "The Native Host Agent cannot confirm the instance and its cleanup.",
		Status: http.StatusServiceUnavailable, Uncertain: true}
}

func nativeMissing() *Error {
	return nativeProblem("PROVIDER_NOT_FOUND", "The Native resource is not visible.", http.StatusNotFound)
}

func (n *Native) writeClaim(receipt nativeClaim) error {
	id, instance := receipt.Resource.ID, receipt.Resource
	name := filepath.Join(n.cfg.Root, "claims", id+".json")
	raw, err := json.Marshal(receipt)
	if err != nil {
		return err
	}
	if instance.State != "stopped" {
		return writeNewNativeFile(name, raw)
	}
	tmp, err := os.CreateTemp(filepath.Dir(name), ".receipt-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	_, writeErr := tmp.Write(raw)
	if err := errors.Join(writeErr, tmp.Sync(), tmp.Close()); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), name); err != nil {
		return err
	}
	return syncNativeDirectory(filepath.Dir(name))
}

func (n *Native) Create(ctx context.Context, req CreateRequest) (Instance, error) {
	return n.createWithDisk(ctx, req, n.cfg.Scratch)
}

func (n *Native) createWithDisk(ctx context.Context, req CreateRequest, disk NativeAsset) (instance Instance, returnErr error) {
	image, ok := n.revision(req.BuildRef)
	if !ok {
		return Instance{}, nativeProblem("INVALID_BUILD", "The Native image is unavailable.", 422)
	}
	return n.createImage(ctx, req, disk, image, false)
}
func (n *Native) createImage(ctx context.Context, req CreateRequest, disk NativeAsset, image nativeImage, disposable bool) (instance Instance, returnErr error) {
	cpus, memory := req.CPUCount, req.MemoryMB
	if cpus == 0 {
		cpus = NativeDefaultCPU
	}
	if memory == 0 {
		memory = NativeDefaultMemoryMiB
	}
	limits := n.limitsSnapshot()
	if !nativeID.MatchString(req.CreationKey) || req.BuildRef != image.build || req.Timeout < time.Second ||
		req.Timeout > 24*time.Hour || cpus < 1 || cpus > limits.MaxVCPU || memory < NativeMinMemoryMiB || memory > limits.MaxMemoryMB ||
		req.DiskSizeMB != 0 && (req.DiskSizeMB < NativeMinDiskMiB || req.DiskSizeMB > limits.MaxDiskMB) {
		err := nativeProblem("INVALID_BUILD", "The Native build, resource bounds or instance deadline are invalid.", 422)
		err.NotDispatched = true
		return Instance{}, err
	}
	end := time.Now().Add(req.Timeout)
	if !req.HardDeadline.IsZero() && req.HardDeadline.Before(end) {
		end = req.HardDeadline
	}
	if !time.Now().Before(end) || req.NativeWorkspace != nil && !validNativeWorkspaceOwner(*req.NativeWorkspace) {
		err := nativeProblem("INVALID_BUILD", "The Native deadline or workspace ownership is invalid.", 422)
		err.NotDispatched = true
		return Instance{}, err
	}
	ctx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	if req.Volume != nil && (!n.AllowsVolumes() || req.NativeWorkspace != nil || !volumeID.MatchString(req.Volume.VolumeID) || !filesystemID.MatchString(req.Volume.FilesystemID) || req.Volume.SizeMiB < MinVolumeMiB || req.Volume.SizeMiB > MaxVolumeMiB || req.Volume.Epoch < 1) {
		problem := volumeError()
		problem.NotDispatched = true
		return Instance{}, problem
	}
	instance = Instance{Volume: req.Volume, ID: req.CreationKey, State: "starting", CPUCount: cpus, MemoryMB: memory, EndAt: end}
	vm, err := n.reserveImage(instance, req.NativeWorkspace, image, disposable)
	if err != nil {
		return Instance{}, err
	}
	defer vm.mu.Unlock()
	defer func() {
		if returnErr != nil {
			reapCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			if err := n.stopLocked(reapCtx, vm); err != nil {
				returnErr = nativeUnknown()
			}
		}
	}()

	if req.Config != nil {
		if disposable || !validGuestIdentity(*req.Config) {
			return Instance{}, badGuestConfig()
		}
		vm.settings = newSettings(*req.Config)
		if req.Config.NetworkEnabled {
			if n.direct || os.Getenv("RUNISLE_NATIVE_EGRESS") != "1" {
				return Instance{}, nativeProblem("UNSUPPORTED_CAPABILITY", "This host has no managed egress.", 422)
			}
			gateway, err := openGateway(ctx, n.cfg.FirstUID+vm.slot)
			if err != nil {
				return Instance{}, networkUnavailable()
			}
			vm.settings.gateway = gateway
		}
	}
	if err := n.prepareWithDisk(ctx, vm, disk, req.DiskSizeMB); err != nil {
		return Instance{}, nativeProblem("NATIVE_ARTIFACT_UNAVAILABLE", "The Native boot artifacts could not be staged.", 503)
	}
	if err := n.launch(ctx, vm); err != nil {
		return Instance{}, nativeProblem("NATIVE_START_FAILED", "The pinned VMM could not be started.", 503)
	}
	vm.expiry = time.AfterFunc(time.Until(vm.instance.EndAt), func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = n.StopAtDeadline(cleanup, Ref{ID: req.CreationKey, CreationKey: req.CreationKey})
	})
	if err := n.boot(ctx, vm); err != nil {
		return Instance{}, err
	}
	vm.instance.State = "running"
	return vm.instance, nil
}

func (n *Native) reserve(instance Instance, workspace *NativeWorkspaceOwner) (*nativeVM, error) {
	image, _ := n.revision(n.build)
	return n.reserveImage(instance, workspace, image, false)
}
func (n *Native) reserveImage(instance Instance, workspace *NativeWorkspaceOwner, image nativeImage, disposable bool) (*nativeVM, error) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if limits := n.limitsLocked(); instance.CPUCount > limits.MaxVCPU || instance.MemoryMB > limits.MaxMemoryMB {
		err := nativeProblem("INVALID_BUILD", "The Native build, resource bounds or instance deadline are invalid.", 422)
		err.NotDispatched = true
		return nil, err
	}
	if !disposable && image.build != n.build {
		if current, ok := n.revision(image.build); !ok || current != image {
			return nil, imageInvalid()
		}
	}
	if _, err := os.Lstat(filepath.Join(n.cfg.Root, "claims", instance.ID+".json")); !errors.Is(err, os.ErrNotExist) {
		return nil, nativeUnknown()
	}
	slot := -1
	for i, used := range n.slots {
		if !used {
			slot = i
			break
		}
	}
	if n.closing || slot < 0 {
		err := nativeProblem("NATIVE_CAPACITY_UNAVAILABLE", "No Native capacity is currently available.", 503)
		err.NotDispatched = true
		return nil, err
	}
	if !n.direct {
		dir := filepath.Join("/sys/fs/cgroup", n.cfg.ParentCgroup, instance.ID)
		if _, err := os.Lstat(dir); !errors.Is(err, os.ErrNotExist) {
			return nil, nativeUnknown()
		}
	}
	if workspace != nil {
		// The caller must not be able to change a reserved owner via its pointer.
		owner := *workspace
		workspace = &owner
		if err := n.reserveWriter(owner); err != nil {
			return nil, err
		}
	}
	if err := n.writeClaim(nativeClaim{Resource: instance, Host: n.fingerprint, CgroupParent: n.cfg.ParentCgroup, Workspace: workspace}); err != nil {
		return nil, nativeUnknown()
	}
	n.slots[slot] = true
	dir := filepath.Join(n.cfg.Root, "vms", instance.ID)
	vm := &nativeVM{image: image, disposable: disposable, instance: instance, workspace: workspace, slot: slot, dir: dir, jail: dir, done: make(chan struct{})}
	vm.mu.Lock()
	if !n.direct {
		vm.jail = filepath.Join(n.cfg.Root, "j", "firecracker", instance.ID, "root")
		vm.cgroup = filepath.Join("/sys/fs/cgroup", n.cfg.ParentCgroup, instance.ID)
	}
	n.vms[instance.ID] = vm
	return vm, nil
}

func (n *Native) prepareWithDisk(ctx context.Context, vm *nativeVM, disk NativeAsset, diskSizeMB int) error {
	if n.cfg.ImageFactory != nil {
		var size int64
		for _, asset := range []NativeAsset{vm.image.kernel, vm.image.root, disk} {
			if asset.Path == "" && vm.instance.Volume != nil {
				continue
			}
			st, err := os.Lstat(asset.Path)
			if err != nil || !st.Mode().IsRegular() || st.Size() <= 0 || st.Size() > 16<<30 {
				return imageInvalid()
			}
			assetSize := st.Size()
			if asset == disk && diskSizeMB > 0 && int64(diskSizeMB)<<20 > assetSize {
				assetSize = int64(diskSizeMB) << 20
			}
			size += assetSize
		}
		if !n.reserveStaging(size) {
			return imageCapacity()
		}
		defer n.releaseStaging(size)
	}
	if err := os.Mkdir(vm.dir, 0700); err != nil {
		return err
	}
	if !n.direct {
		if err := os.MkdirAll(vm.jail, 0750); err != nil {
			return err
		}
	}
	for _, input := range []struct {
		asset NativeAsset
		name  string
		mode  os.FileMode
	}{
		{vm.image.kernel, "vmlinux", 0444},
		{vm.image.root, "root.ext4", 0444},
		{disk, "work.ext4", 0600},
	} {
		if input.name == "work.ext4" && vm.instance.Volume != nil {
			if err := n.mountVolume(vm); err != nil {
				return err
			}
			continue
		}
		f, err := os.OpenFile(filepath.Join(vm.jail, input.name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, input.mode)
		if err != nil {
			return err
		}
		copyErr := copyNativeAsset(ctx, input.asset, f)
		if copyErr == nil && !n.direct {
			copyErr = f.Chown(n.cfg.FirstUID+vm.slot, n.cfg.FirstGID+vm.slot)
		}
		if err := errors.Join(copyErr, f.Close()); err != nil {
			return err
		}
	}
	if vm.instance.Volume == nil && diskSizeMB > 0 {
		work := filepath.Join(vm.jail, "work.ext4")
		target := int64(diskSizeMB) << 20
		if err := resizeNativeWorkDisk(ctx, work, target, !n.direct, n.cfg.FirstUID+vm.slot, n.cfg.FirstGID+vm.slot); err != nil {
			return err
		}
	}
	return nil
}

func resizeNativeWorkDisk(ctx context.Context, path string, target int64, chown bool, uid, gid int) error {
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("Native work disk is not a regular file")
	}
	if target < info.Size() {
		return fmt.Errorf("cannot shrink Native work disk from %d to %d bytes", info.Size(), target)
	}
	if target > info.Size() {
		if err := os.Truncate(path, target); err != nil {
			return err
		}
		command := exec.CommandContext(ctx, "/usr/sbin/resize2fs", path)
		if output, err := command.CombinedOutput(); err != nil {
			return fmt.Errorf("resize2fs failed: %w: %s", err, strings.TrimSpace(string(output)))
		}
	}
	if err := os.Chmod(path, 0600); err != nil {
		return err
	}
	if chown {
		if err := os.Chown(path, uid, gid); err != nil {
			return err
		}
	}
	return nil
}

func (n *Native) launch(ctx context.Context, vm *nativeVM) error {
	var cmd *exec.Cmd
	if n.direct {
		cmd = exec.Command(n.cfg.Firecracker.Path, "--api-sock", filepath.Join(vm.jail, "api.sock"), "--id", vm.instance.ID)
	} else {
		for _, asset := range []NativeAsset{n.cfg.Jailer, n.cfg.Firecracker} {
			if err := trustedNativePath(asset.Path, 0, true); err != nil {
				return err
			}
			if err := copyNativeAsset(ctx, asset, io.Discard); err != nil {
				return err
			}
		}
		cmd = exec.Command(n.cfg.Jailer.Path, "--id", vm.instance.ID, "--exec-file", n.cfg.Firecracker.Path,
			"--chroot-base-dir", filepath.Join(n.cfg.Root, "j"),
			"--uid", strconv.Itoa(n.cfg.FirstUID+vm.slot), "--gid", strconv.Itoa(n.cfg.FirstGID+vm.slot),
			"--cgroup-version", "2", "--parent-cgroup", n.cfg.ParentCgroup,
			"--cgroup", fmt.Sprintf("cpu.max=%d 100000", vm.instance.CPUCount*100000),
			"--cgroup", fmt.Sprintf("memory.max=%d", (vm.instance.MemoryMB+NativeVMMOverheadMiB)<<20),
			"--cgroup", fmt.Sprintf("pids.max=%d", 64+4*vm.instance.CPUCount),
			"--resource-limit", "no-file=128", "--", "--api-sock", "/api.sock")
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	cmd.Stdin = nil
	cmd.Stdout, cmd.Stderr = &vm.log, &vm.log
	if vm.settings != nil && vm.settings.gateway != nil {
		cmd.Args = append(cmd.Args[:5:5], append([]string{"--netns", vm.settings.gateway.namespace()}, cmd.Args[5:]...)...)
	}
	cmd.Dir = vm.dir
	if err := ctx.Err(); err != nil {
		return err
	}
	started := make(chan error, 1)
	go func() {
		// Linux parent-death signaling is tied to the thread that starts the VMM.
		goruntime.LockOSThread()
		defer goruntime.UnlockOSThread()
		err := cmd.Start()
		started <- err
		if err == nil {
			_ = cmd.Wait()
		}
		close(vm.done)
	}()
	if err := <-started; err != nil {
		return err
	}
	vm.command = cmd
	return nil
}

type nativeLog struct {
	mu   sync.Mutex
	data []byte
}

func (l *nativeLog) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.data = append(l.data, data[:min(len(data), (32<<10)-len(l.data))]...)
	return len(data), nil
}

func waitNativeAPI(ctx context.Context, vm *nativeVM) error {
	poll := time.NewTicker(25 * time.Millisecond)
	defer poll.Stop()
	for {
		if err := nativeAPI(ctx, vm, http.MethodGet, "/", nil, nil); err == nil {
			return nil
		}
		select {
		case <-ctx.Done():
			return nativeProblem("NATIVE_START_FAILED", "Private VMM API did not become ready.", 503)
		case <-vm.done:
			return nativeProblem("NATIVE_START_FAILED", "VMM exited before the private API became ready.", 503)
		case <-poll.C:
		}
	}
}

func (n *Native) boot(ctx context.Context, vm *nativeVM) error {
	if err := waitNativeAPI(ctx, vm); err != nil {
		return err
	}
	prefix := "/"
	if n.direct {
		prefix = "./"
	}
	bootArgs := "console=ttyS0 reboot=k panic=1 quiet init=/sbin/runisle-guest runisle.incarnation=" + vm.instance.ID
	if vm.image.helper {
		bootArgs = "console=ttyS0 reboot=k panic=1 quiet init=/sbin/image-init"
	}
	if a := vm.instance.Volume; a != nil {
		bootArgs += fmt.Sprintf(" runisle.volume=%s,%d,%d", a.FilesystemID, a.SizeMiB, a.Epoch)
	}
	ethernet := vm.settings != nil && vm.settings.gateway != nil
	if ethernet {
		bootArgs += " ip=192.0.2.2::192.0.2.1:255.255.255.252::eth0:off sysctl.net.ipv4.ping_group_range=\"1000 1000\""
	}
	for _, request := range []struct {
		path string
		body map[string]any
	}{
		{"/boot-source", map[string]any{"kernel_image_path": prefix + "vmlinux",
			"boot_args": bootArgs}},
		{"/machine-config", map[string]any{"vcpu_count": vm.instance.CPUCount, "mem_size_mib": vm.instance.MemoryMB, "smt": false}},
		{"/drives/root", map[string]any{"drive_id": "root", "path_on_host": prefix + "root.ext4", "is_root_device": true, "is_read_only": true, "io_engine": "Sync"}},
		{"/drives/work", map[string]any{"drive_id": "work", "path_on_host": prefix + "work.ext4", "is_root_device": false, "is_read_only": false, "io_engine": "Sync"}},
		{"/vsock", map[string]any{"guest_cid": 3, "uds_path": prefix + "v.sock"}},
		{"/actions", map[string]any{"action_type": "InstanceStart"}},
	} {
		if ethernet && request.path == "/actions" {
			nic := map[string]string{"iface_id": "eth0", "guest_mac": guestMAC, "host_dev_name": tapDevice}
			if err := nativeAPI(ctx, vm, http.MethodPut, "/network-interfaces/eth0", nic, nil); err != nil {
				return networkUnavailable()
			}
		}
		if err := nativeAPI(ctx, vm, http.MethodPut, request.path, request.body, nil); err != nil {
			return err
		}
	}
	return nil
}

func nativeAPI(ctx context.Context, vm *nativeVM, method, path string, body, destination any) error {
	limit := 3 * time.Second
	if path == "/snapshot/create" || path == "/snapshot/load" {
		limit = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var input io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		input = bytes.NewReader(raw)
	}
	transport := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(vm.jail, "api.sock"))
	}}
	req, err := http.NewRequestWithContext(ctx, method, "http://firecracker"+path, input)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	response, err := transport.RoundTrip(req)
	if err != nil {
		return nativeUnknown()
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nativeProblem("NATIVE_VMM_REJECTED", fmt.Sprintf("Firecracker rejected %s %s (HTTP %d).", method, path, response.StatusCode), 409)
	}
	if destination != nil {
		return json.NewDecoder(io.LimitReader(response.Body, 8192)).Decode(destination)
	}
	return nil
}

func (n *Native) lookup(ref Ref) (*nativeVM, error) {
	if ref.ID != ref.CreationKey || !nativeID.MatchString(ref.ID) {
		return nil, nativeMissing()
	}
	n.mu.Lock()
	vm := n.vms[ref.ID]
	n.mu.Unlock()
	if vm != nil {
		return vm, nil
	}
	receipt, err := n.loadClaim(ref.ID)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nativeMissing()
	}
	if err != nil || receipt.Resource.State != "stopped" {
		return nil, nativeUnknown()
	}
	return &nativeVM{instance: receipt.Resource, cleaned: true}, nil
}

func (n *Native) Get(ctx context.Context, ref Ref) (Instance, error) {
	vm, err := n.lookup(ref)
	if err != nil {
		return Instance{}, err
	}
	vm.mu.Lock()
	defer vm.mu.Unlock()
	if vm.cleaned {
		return vm.instance, nil
	}
	if !time.Now().Before(vm.instance.EndAt) {
		if err := n.stopAndPreserveLocked(ctx, vm, true); err != nil {
			return Instance{}, nativeUnknown()
		}
		return vm.instance, nil
	}
	select {
	case <-vm.done:
		if err := n.stopAndPreserveLocked(ctx, vm, true); err != nil {
			return Instance{}, nativeUnknown()
		}
		return vm.instance, nil
	default:
	}
	var observed struct {
		State      string `json:"state"`
		VMMVersion string `json:"vmm_version"`
	}
	ctx, cancel := context.WithDeadline(ctx, vm.instance.EndAt)
	defer cancel()
	if err := nativeAPI(ctx, vm, http.MethodGet, "/", nil, &observed); err != nil {
		return Instance{}, err
	}
	if observed.VMMVersion != strings.TrimPrefix(NativeFirecrackerVersion, "v") &&
		observed.VMMVersion != NativeFirecrackerVersion {
		return Instance{}, nativeProblem("NATIVE_VERSION_MISMATCH", "Native VMM version differs from the pinned release.", 409)
	}
	switch observed.State {
	case "Running", "Paused":
		vm.instance.State = strings.ToLower(observed.State)
	default:
		vm.instance.State = "starting"
	}
	return vm.instance, nil
}

func (n *Native) FindCreation(ctx context.Context, key string) (Instance, error) {
	return n.Get(ctx, Ref{ID: key, CreationKey: key})
}

func (n *Native) Connect(ctx context.Context, ref Ref, _ time.Duration) (Instance, error) {
	instance, err := n.Get(ctx, ref)
	if err != nil {
		return Instance{}, err
	}
	if instance.State != "running" {
		return Instance{}, nativeProblem("INVALID_STATE", "The Native Guest is not running.", 409)
	}
	if _, err := n.Probe(ctx, ref, n.imageMarker(ref)); err != nil {
		return Instance{}, err
	}
	return n.Get(ctx, ref)
}

func (n *Native) Kill(ctx context.Context, ref Ref) error {
	return n.stop(ctx, ref, false)
}

func (n *Native) StopAtDeadline(ctx context.Context, ref Ref) error {
	return n.stop(ctx, ref, true)
}

func (n *Native) stop(ctx context.Context, ref Ref, preserve bool) error {
	vm, err := n.lookup(ref)
	if err != nil {
		return err
	}
	vm.mu.Lock()
	defer vm.mu.Unlock()
	return n.stopAndPreserveLocked(ctx, vm, preserve)
}

func (n *Native) stopLocked(ctx context.Context, vm *nativeVM) error {
	return n.stopAndPreserveLocked(ctx, vm, false)
}

func (n *Native) stopAndPreserveLocked(ctx context.Context, vm *nativeVM, preserve bool) error {
	if vm.cleaned {
		return nil
	}
	if vm.settings != nil && vm.settings.gateway != nil {
		vm.settings.gateway.close()
	}
	if vm.expiry != nil {
		vm.expiry.Stop()
	}
	if vm.command != nil {
		if err := vm.command.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
			return err
		}
		select {
		case <-vm.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if vm.cgroup != "" {
		if err := reapNativeCgroup(ctx, vm.cgroup); err != nil {
			return err
		}
	}
	final := vm.instance
	if final.Volume != nil {
		if err := n.returnVolume(vm.jail, final, vm.volumeLock); err != nil {
			return err
		}
		vm.volumeLock = nil
	} else if n.AllowsVolumes() && !vm.disposable && vm.workspace == nil && preserve && final.GracefulShutdown {
		// 未绑定工作区的原工作盘也要保留，避免换盘时覆盖旧 Guest 的数据。
		asset, err := n.preserveWorkspaceDisk(vm.jail, final.ID, NativeWorkspaceOwner{})
		if err != nil || asset == nil {
			return volumeError()
		}
		final.ScratchPreserved = true
	}
	if vm.workspace != nil && (preserve || !time.Now().Before(final.EndAt)) {
		recovery, err := n.preserveWorkspaceDisk(vm.jail, final.ID, *vm.workspace)
		if err != nil {
			return err
		}
		final.WorkspaceRecovery = recovery
	}
	if vm.cgroup != "" {
		if err := os.RemoveAll(filepath.Dir(vm.jail)); err != nil {
			return err
		}
	}
	if err := os.RemoveAll(vm.dir); err != nil {
		return err
	}
	final.State = "stopped"
	if err := n.writeClaim(nativeClaim{Resource: final, Host: n.fingerprint, CgroupParent: n.cfg.ParentCgroup, Workspace: vm.workspace}); err != nil {
		return err
	}
	vm.cleaned, vm.instance = true, final
	n.mu.Lock()
	n.slots[vm.slot] = false
	delete(n.vms, final.ID)
	n.mu.Unlock()
	return nil
}

func (n *Native) Close(ctx context.Context) error {
	n.mu.Lock()
	n.closing = true
	refs := make([]Ref, 0, len(n.vms))
	for id := range n.vms {
		refs = append(refs, Ref{ID: id, CreationKey: id})
	}
	n.mu.Unlock()
	var problems []error
	for _, ref := range refs {
		problems = append(problems, n.stop(ctx, ref, true))
	}
	return errors.Join(errors.Join(problems...), n.lock.Close())
}

func (n *Native) SetResidentPause(ctx context.Context, ref Ref, pause bool) error {
	if !n.AllowsResidentPause() {
		return nativeProblem("UNSUPPORTED_CAPABILITY", "Resident pause has not been enabled for this Native Host.", 422)
	}
	n.snapshotMu.Lock()
	defer n.snapshotMu.Unlock()
	vm, err := n.lookup(ref)
	if err != nil {
		return err
	}
	vm.mu.Lock()
	if vm.capturedSnapshot != "" && !pause {
		capture := vm.capturedSnapshot
		vm.mu.Unlock()
		return n.resumeCapturedVM(ctx, vm, ref, capture)
	}
	defer vm.mu.Unlock()
	if vm.cleaned || !time.Now().Before(vm.instance.EndAt) {
		return nativeProblem("EXPIRED", "The Native instance is no longer running.", 409)
	}
	if vm.snapshotting {
		return nativeProblem("GUEST_BUSY", "The Native instance belongs to a snapshot operation.", 409)
	}
	ctx, cancel := context.WithDeadline(ctx, vm.instance.EndAt)
	defer cancel()
	state := "Resumed"
	if pause {
		state = "Paused"
	}
	return nativeAPI(ctx, vm, http.MethodPatch, "/vm", map[string]string{"state": state}, nil)
}

func (n *Native) guest(ctx context.Context, ref Ref, request nativeguest.Request) (nativeguest.Response, error) {
	return n.guestCall(ctx, ref, request, nil, nil)
}

func (n *Native) guestCall(ctx context.Context, ref Ref, request nativeguest.Request, source io.Reader, destination io.Writer) (nativeguest.Response, error) {
	var response nativeguest.Response
	conn, reader, err := n.dialGuest(ctx, ref)
	if err != nil {
		return response, err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := json.NewEncoder(conn).Encode(request); err != nil {
		return response, nativeUnknown()
	}
	if source != nil {
		var count int64
		if request.FileTransfer != nil {
			count = request.FileTransfer.Size
		} else {
			count = request.Import.Size
		}
		if _, err := io.CopyN(conn, source, count); err != nil {
			return response, nativeUnknown()
		}
	}
	var size int64
	var digest string
	if destination != nil && request.Artifact == nil {
		size, digest, err = nativeguest.ReceiveArchive(reader, destination)
		if err != nil {
			return response, nativeUnknown()
		}
	}
	if err := nativeguest.ReadFrame(reader, &response, nativeguest.MaxFrame); err != nil {
		return response, nativeUnknown()
	}
	switch response.Error {
	case "":
		if request.Artifact != nil {
			if response.Artifact == nil || response.File != nil || response.Archive != nil {
				return response, nativeUnknown()
			}
			receipt := *response.Artifact
			if err := validateArtifactReceipt(*request.Artifact, receipt); err != nil {
				return response, err
			}
			if receipt.Length > 0 {
				if destination == nil {
					return response, nativeUnknown()
				}
				if _, err := io.CopyN(destination, reader, receipt.Length); err != nil {
					return response, nativeUnknown()
				}
			}
			return response, nil
		}
		if request.FileTransfer != nil {
			if response.File == nil {
				return response, nativeUnknown()
			}
			result := GuestFile(*response.File)
			if err := receiveNativeFile(reader, *request.FileTransfer, &result); err != nil {
				return response, err
			}
			response.File.Content = result.Content
			return response, nil
		}
		if (source != nil && (response.Archive == nil || *response.Archive != *request.Import)) ||
			(destination != nil && (response.Archive == nil || !response.Archive.Valid() ||
				response.Archive.Binding != request.Export.Binding || response.Archive.Size != size || response.Archive.SHA256 != digest)) {
			return response, nativeUnknown()
		}
		return response, nil
	case "PROVIDER_NOT_FOUND":
		return response, nativeMissing()
	case "INVALID_ARGUMENT":
		return response, nativeProblem(response.Error, "The Native Guest rejected the request.", 400)
	case "PTY_INPUT_PENDING", "PTY_CLOSE_PENDING":
		return response, &Error{Code: response.Error, Message: "The Native Guest has not acknowledged the complete terminal action.", Status: 503, Uncertain: true}
	case "PTY_SESSION_MISSING":
		return response, nativeProblem(response.Error, "The terminal is absent from this Native Guest.", 404)
	case "DEBUG_SESSION_MISSING":
		return response, nativeProblem(response.Error, "The debug session is absent from this Native Guest.", 404)
	case "DEBUG_STOP_PENDING", "DEBUG_SESSION_UNVERIFIED":
		return response, &Error{Code: response.Error, Message: "The Native Guest has not confirmed the debug operation.", Status: 503, Uncertain: true}
	case "INVALID_DEBUG_STATE":
		return response, nativeProblem(response.Error, "The debug adapter cannot apply this action in the current state.", 409)
	case "DEBUG_BREAKPOINT_UNVERIFIED":
		return response, nativeProblem(response.Error, "The adapter could not verify every breakpoint. Check the source and executable, then replace the breakpoint list.", 422)
	case "EXECUTION_PENDING":
		return response, &Error{Code: response.Error, Message: "The Native Guest execution is still running.", Status: 503, Uncertain: true}
	case "STALE_CURSOR", "GUEST_BUSY", "SYNC_CONFLICT", "IDEMPOTENCY_CONFLICT", "EXECUTION_EXISTS", "PTY_INPUT_SEQUENCE", "PTY_CLOSED", "PTY_SESSION_LIMIT":
		return response, nativeProblem(response.Error, "The Native Guest operation conflicts with current state.", 409)
	default:
		return response, nativeProblem(response.Error, "The Native Guest could not complete the operation.", 422)
	}
}

func (n *Native) dialGuest(ctx context.Context, ref Ref) (net.Conn, *bufio.Reader, error) {
	vm, err := n.lookup(ref)
	if err != nil {
		return nil, nil, err
	}
	vm.mu.Lock()
	cleaned, endAt := vm.cleaned, vm.instance.EndAt
	socket := filepath.Join(vm.jail, "v.sock")
	vm.mu.Unlock()
	if cleaned {
		return nil, nil, nativeMissing()
	}
	deadline, ok := ctx.Deadline()
	if !ok || endAt.Before(deadline) {
		deadline = endAt
	}
	conn, err := (&net.Dialer{Deadline: deadline}).DialContext(ctx, "unix", socket)
	if err != nil {
		return nil, nil, nativeUnknown()
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if err := conn.SetDeadline(deadline); err != nil {
		conn.Close()
		return nil, nil, nativeUnknown()
	}
	if _, err := fmt.Fprintf(conn, "CONNECT %d\n", nativeguest.Port); err != nil {
		conn.Close()
		return nil, nil, nativeUnknown()
	}
	reader := bufio.NewReader(conn)
	line, err := reader.ReadSlice('\n')
	if err != nil || len(line) > 32 || !strings.HasPrefix(string(line), "OK ") {
		conn.Close()
		return nil, nil, nativeUnknown()
	}
	port := strings.TrimSuffix(string(line[3:]), "\n")
	value, err := strconv.ParseUint(port, 10, 32)
	if err != nil || value == 0 {
		conn.Close()
		return nil, nil, nativeUnknown()
	}
	return conn, reader, nil
}

func (n *Native) Probe(ctx context.Context, ref Ref, marker string) (Readiness, error) {
	ticker := time.NewTicker(75 * time.Millisecond)
	defer ticker.Stop()
	for {
		short, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
		reply, err := n.guest(short, ref, nativeguest.Request{Action: "ready"})
		cancel()
		if err == nil {
			if reply.Ready == nil || reply.Ready.Incarnation != ref.ID || reply.Ready.Version != nativeguest.Version || reply.Ready.Kernel == "" {
				return Readiness{}, nativeProblem("GUEST_NOT_READY", "The Native Guest did not prove its incarnation and Agent version.", 409)
			}
			if reply.Ready.Quiesced {
				return Readiness{}, nativeProblem("GUEST_BUSY", "The Native Guest is quiesced for a snapshot.", 409)
			}
			if reply.Ready.MarkerSHA256 != marker || marker != n.imageMarker(ref) {
				return Readiness{GuestAgentReady: true}, nativeProblem("GUEST_BUILD_MISMATCH", "The Native Guest build marker differs from the pinned artifact.", 409)
			}
			vm, err := n.lookup(ref)
			if err != nil {
				return Readiness{}, err
			}
			vm.mu.Lock()
			binding := vm.instance.Volume
			vm.mu.Unlock()
			if binding != nil && (reply.Ready.VolumeID != binding.FilesystemID || reply.Ready.VolumeMiB != binding.SizeMiB || reply.Ready.VolumeEpoch != binding.Epoch) {
				return Readiness{}, volumeError()
			}
			return Readiness{Volume: binding, GuestAgentReady: true, BuildVerified: true, GuestAgentVersion: reply.Ready.Version,
				GuestAgentSHA256: reply.Ready.AgentSHA256, GuestKernel: reply.Ready.Kernel, PTYSupported: reply.Ready.PTYSupported,
				DebugAdapters: n.verifiedDebugTools(reply.Ready.DebugAdapters)}, nil
		}
		if !IsUncertain(err) {
			return Readiness{}, err
		}
		vm, lookupErr := n.lookup(ref)
		if lookupErr != nil {
			return Readiness{}, lookupErr
		}
		select {
		case <-ctx.Done():
			return Readiness{}, nativeProblem("GUEST_NOT_READY", "The Native Guest Agent did not answer before the deadline.", 503)
		case <-vm.done:
			return Readiness{}, nativeProblem("GUEST_NOT_READY", "The Native VMM exited before the Guest Agent became ready.", 503)
		case <-ticker.C:
		}
	}
}

func (n *Native) Exec(ctx context.Context, ref Ref, command Command) (Exit, error) {
	if command.PTY != nil {
		return Exit{}, nativeProblem("UNSUPPORTED_CAPABILITY", "Native PTY is unavailable.", 422)
	}
	input := nativeguest.Command{Executable: command.Executable, Args: command.Args,
		Directory: command.Directory, Env: command.Env, Timeout: command.Timeout}
	action := "exec"
	if command.Capture {
		action = "exec_capture"
	}
	return n.guestExit(ctx, ref, nativeguest.Request{Action: action, Tag: command.Tag, Command: &input})
}

func (n *Native) ReconnectExec(ctx context.Context, ref Ref, tag string) (Exit, error) {
	return n.guestExit(ctx, ref, nativeguest.Request{Action: "result", Tag: tag})
}

func (n *Native) TerminateExec(ctx context.Context, ref Ref, tag string) error {
	_, err := n.guestExit(ctx, ref, nativeguest.Request{Action: "cancel", Tag: tag})
	return err
}

func (n *Native) guestExit(ctx context.Context, ref Ref, request nativeguest.Request) (Exit, error) {
	response, err := n.guest(ctx, ref, request)
	if err != nil {
		return Exit{}, err
	}
	observed := response.Exit
	if observed == nil {
		return Exit{}, nativeUnknown()
	}
	return Exit{PID: observed.PID, Code: observed.Code, Stdout: observed.Stdout, Stderr: observed.Stderr,
		Truncated: observed.Truncated, TimedOut: observed.TimedOut, Cancelled: observed.Cancelled}, nil
}
