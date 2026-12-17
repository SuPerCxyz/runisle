package nativeguest

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"runisle/internal/guestarchive"
)

const (
	credential    = 1000
	groupPath     = "/sys/fs/cgroup/runisle-job"
	maxExecutions = 256
	maxReceipts   = 512
)

var tokenPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)

type execution struct {
	stdout, stderr *capture
	cancel         context.CancelFunc
	done           chan struct{}
	result         Response
	testService    bool
}

type receipt struct {
	input [32]byte
	file  File
}

type agent struct {
	ready            Ready
	root             *os.Root
	mu               sync.Mutex
	running          bool
	poisoned         bool
	executions       map[string]*execution
	order            []string
	receipts         map[string]receipt
	directories      map[string]directoryReceipt
	workspaceUsed    bool
	workspaceBinding *guestarchive.Receipt
	snapshotToken    string
	shuttingDown     bool
	terminals        map[string]*guestTerminal
	lastTerminal     *guestTerminal
	debug            *debugSession
}

func Run() error {
	if os.Getpid() != 1 || os.Geteuid() != 0 {
		return errors.New("guest agent must be the trusted Guest init")
	}
	if err := initializeBrowserFixture(); err != nil {
		return err
	}
	for _, mount := range []struct {
		dev, dir, fs, data string
		flags              uintptr
	}{
		{"", "/", "", "", unix.MS_REMOUNT | unix.MS_RDONLY | unix.MS_NOSUID},
		{"proc", "/proc", "proc", "", unix.MS_NODEV | unix.MS_NOEXEC | unix.MS_NOSUID},
		{"sys", "/sys", "sysfs", "", unix.MS_RDONLY | unix.MS_NODEV | unix.MS_NOEXEC | unix.MS_NOSUID},
		{"cgroup", "/sys/fs/cgroup", "cgroup2", "", unix.MS_NODEV | unix.MS_NOEXEC | unix.MS_NOSUID},
		{"tmp", "/tmp", "tmpfs", "mode=1777,size=67108864", unix.MS_NODEV | unix.MS_NOSUID},
	} {
		if err := unix.Mount(mount.dev, mount.dir, mount.fs, mount.flags, mount.data); err != nil {
			return fmt.Errorf("mount %s: %w", mount.dir, err)
		}
	}
	volume, err := mountWorkDisk()
	if err != nil {
		return err
	}
	if err := os.Chown(Workspace, credential, credential); err != nil {
		return err
	}
	if err := os.WriteFile("/sys/fs/cgroup/cgroup.subtree_control", []byte("+pids +memory"), 0); err != nil {
		return err
	}
	marker, err := os.ReadFile("/usr/local/share/runisle-build")
	if err != nil {
		return err
	}
	self, err := os.Open("/proc/self/exe")
	if err != nil {
		return err
	}
	agentHash := sha256.New()
	_, hashErr := io.Copy(agentHash, self)
	if err := errors.Join(hashErr, self.Close()); err != nil {
		return err
	}
	raw, err := os.ReadFile("/proc/cmdline")
	if err != nil {
		return err
	}
	var id string
	for _, field := range strings.Fields(string(raw)) {
		if value, found := strings.CutPrefix(field, "runisle.incarnation="); found {
			id = value
		}
	}
	if !tokenPattern.MatchString(id) {
		return errors.New("missing boot incarnation")
	}
	var uts unix.Utsname
	if err := unix.Uname(&uts); err != nil {
		return err
	}
	root, err := os.OpenRoot(Workspace)
	if err != nil {
		return err
	}
	defer root.Close()
	a := &agent{
		ready: Ready{VolumeID: volume.VolumeID, VolumeEpoch: volume.VolumeEpoch, VolumeMiB: volume.VolumeMiB, ProtectedFiles: true, Version: Version, Incarnation: id, Kernel: unix.ByteSliceToString(uts.Release[:]),
			MarkerSHA256: digest(marker), AgentSHA256: hex.EncodeToString(agentHash.Sum(nil)), PTYSupported: probePTY(), DebugAdapters: debugAdapters()}, root: root,
		executions: make(map[string]*execution), receipts: make(map[string]receipt),
		terminals: make(map[string]*guestTerminal),
	}
	return a.listen()
}

func (a *agent) listen() error {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: Port}); err != nil {
		return err
	}
	if err := unix.Listen(fd, 16); err != nil {
		return err
	}
	slots := make(chan struct{}, 16)
	for {
		child, peer, err := unix.Accept4(fd, unix.SOCK_CLOEXEC|unix.SOCK_NONBLOCK)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return err
		}
		if vm, ok := peer.(*unix.SockaddrVM); !ok || vm.CID != unix.VMADDR_CID_HOST {
			unix.Close(child)
			continue
		}
		select {
		case slots <- struct{}{}:
			go func() {
				defer func() { <-slots }()
				file := os.NewFile(uintptr(child), "host-vsock")
				defer file.Close()
				a.handle(file)
			}()
		default:
			unix.Close(child)
		}
	}
}

func (a *agent) handle(file *os.File) {
	if err := file.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return
	}
	var req Request
	reader := bufio.NewReader(file)
	if err := ReadFrame(reader, &req, MaxFrame); err != nil {
		return
	}
	if req.Action == "shutdown" {
		if a.confirmShutdown(file, reader, req) {
			// Firecracker on x86 exits on the i8042 reset (reboot=k).
			_ = unix.Reboot(unix.LINUX_REBOOT_CMD_RESTART)
			a.abortShutdown()
		}
		return
	}
	if req.Action == "file_transfer" {
		if err := file.SetDeadline(time.Now().Add(ArchiveTimeout)); err != nil {
			return
		}
		response := a.transfer(req, reader)
		var body []byte
		if response.File != nil {
			meta := *response.File
			body = meta.Content
			meta.Content = nil
			response.File = &meta
		}
		if err := json.NewEncoder(file).Encode(response); err == nil && len(body) != 0 {
			_, _ = file.Write(body)
		}
		return
	}
	if req.Action == "artifact_range" {
		if err := file.SetDeadline(time.Now().Add(ArchiveTimeout)); err != nil {
			return
		}
		response, body := a.artifactRange(req)
		if err := json.NewEncoder(file).Encode(response); err == nil && len(body) != 0 {
			_, _ = file.Write(body)
		}
		return
	}
	if req.Action == "workspace_import" || req.Action == "workspace_export" {
		ctx, cancel := context.WithTimeout(context.Background(), ArchiveTimeout)
		defer cancel()
		deadline, _ := ctx.Deadline()
		if err := file.SetDeadline(deadline); err != nil {
			return
		}
		var writer io.Writer = file
		if req.Action == "workspace_export" {
			writer = ArchiveWriter{file}
		}
		response := a.archive(ctx, req, reader, writer)
		if chunked, ok := writer.(ArchiveWriter); ok {
			if err := chunked.End(); err != nil {
				return
			}
		}
		_ = json.NewEncoder(file).Encode(response)
		return
	}
	if (req.Action == "exec" || req.Action == "exec_capture") && req.Command != nil && req.Command.Timeout > 0 && req.Command.Timeout <= 24*time.Hour {
		if err := file.SetDeadline(time.Now().Add(req.Command.Timeout + 5*time.Second)); err != nil {
			return
		}
	}
	if req.Action == "debug" {
		if err := file.SetDeadline(time.Now().Add(22 * time.Second)); err != nil {
			return
		}
	}
	_ = json.NewEncoder(file).Encode(a.dispatch(req))
}

func (a *agent) dispatch(req Request) Response {
	switch req.Action {
	case "ready":
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.poisoned {
			return Response{Error: "GUEST_CLEANUP_UNVERIFIED"}
		}
		ready := a.ready
		// Older Hosts reject unknown fields, so only advertise to a tagged probe.
		if req.Tag == ShutdownV1 {
			ready.ShutdownProtocol = ShutdownV1
		}
		if req.Tag == ArtifactRangeV1 {
			ready.LargeArtifacts = true
		} else {
			ready.LargeArtifacts = false
		}
		ready.Quiesced = a.snapshotToken != "" || a.shuttingDown
		return Response{Ready: &ready}
	case "debug":
		return a.debugRequest(req.Debug)
	case "exec", "exec_capture":
		return a.start(req)
	case "output":
		return a.output(req)
	case "pty":
		return a.terminal(req.PTY)
	case "test_service_start", "test_port_accept", "test_port_connect", "test_port_bind", "test_port_export":
		return retiredTestPort()
	case "result", "cancel":
		a.mu.Lock()
		e := a.executions[req.Tag]
		a.mu.Unlock()
		if e == nil {
			return Response{Error: "PROVIDER_NOT_FOUND"}
		}
		if req.Action == "cancel" {
			e.cancel()
		}
		select {
		case <-e.done:
			return e.result
		case <-time.After(3 * time.Second):
			return Response{Error: "EXECUTION_PENDING"}
		}
	case "network", "preview":
		return a.preview(req)
	case "processes", "metrics":
		return a.inspect(req)
	case "directory":
		return a.directory(req)
	case "snapshot_prepare", "snapshot_release", "snapshot_rebind":
		return a.snapshot(req)
	default:
		return Response{Error: "UNSUPPORTED_CAPABILITY"}
	}
}

func (a *agent) start(req Request) Response {
	if !tokenPattern.MatchString(req.Tag) || !validCommand(req.Command) {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	a.mu.Lock()
	if a.executions[req.Tag] != nil {
		a.mu.Unlock()
		return Response{Error: "EXECUTION_EXISTS"}
	}
	if a.running || a.poisoned || a.snapshotToken != "" || a.shuttingDown {
		a.mu.Unlock()
		return Response{Error: "GUEST_BUSY"}
	}
	if len(a.order) >= maxExecutions {
		delete(a.executions, a.order[0])
		a.order = a.order[1:]
	}
	ctx, cancel := context.WithTimeout(context.Background(), req.Command.Timeout)
	e := &execution{cancel: cancel, done: make(chan struct{})}
	// Serial execution: only the latest capture can be read by a worker.
	if len(a.order) > 0 {
		if last := a.executions[a.order[len(a.order)-1]]; last != nil {
			last.stdout, last.stderr = nil, nil
		}
	}
	if req.Action == "exec_capture" {
		e.stdout, e.stderr = &capture{}, &capture{}
	}
	a.executions[req.Tag] = e
	a.order = append(a.order, req.Tag)
	a.running = true
	a.workspaceUsed = true
	a.mu.Unlock()
	result := runProgram(ctx, req.Command, e)
	cancel()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.running = false
	a.poisoned = result.Error == "GUEST_CLEANUP_UNVERIFIED"
	e.result = result
	close(e.done)
	return e.result
}

func validCommand(c *Command) bool {
	if c == nil || !strings.HasPrefix(c.Executable, "/") || !fs.ValidPath(strings.TrimPrefix(c.Executable, "/")) ||
		c.Executable == "/" || len(c.Executable) > 4096 ||
		(c.Directory != Workspace && (!strings.HasPrefix(c.Directory, Workspace+"/") ||
			!fs.ValidPath(strings.TrimPrefix(c.Directory, Workspace+"/")))) ||
		strings.ContainsRune(c.Directory, 0) || c.Timeout <= 0 || c.Timeout > 24*time.Hour ||
		len(c.Args) > 256 || len(c.Env) > 256 {
		return false
	}
	total := len(c.Executable) + len(c.Directory)
	for _, value := range append(slices.Clone(c.Args), c.Executable) {
		if len(value) > 16384 || strings.ContainsRune(value, 0) {
			return false
		}
		total += len(value)
	}
	for name, value := range c.Env {
		if name == "" || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
			return false
		}
		total += len(name) + len(value)
	}
	return total <= MaxProgram
}

func runProgram(ctx context.Context, c *Command, e *execution) (response Response) {
	if err := os.Mkdir(groupPath, 0700); err != nil {
		return Response{Error: "GUEST_CLEANUP_UNVERIFIED"}
	}
	defer func() {
		if err := cleanupGroup(); err != nil {
			response.Error = "GUEST_CLEANUP_UNVERIFIED"
		}
	}()
	group, err := configureExecutionGroup()
	if err != nil {
		return Response{Error: "GUEST_LIMIT_UNAVAILABLE"}
	}
	defer group.Close()
	cmd, cwd, err := restrictedCommand(ctx, c, group)
	if err != nil {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	defer cwd.Close()
	stdout, stderr := boundedOutput{}, boundedOutput{}
	cmd.Stdout, cmd.Stderr = captureWriter(&stdout, e.stdout), captureWriter(&stderr, e.stderr)
	if err := cmd.Start(); err != nil {
		if ctx.Err() != nil {
			return Response{Exit: &Exit{Code: -1, Cancelled: errors.Is(ctx.Err(), context.Canceled),
				TimedOut: errors.Is(ctx.Err(), context.DeadlineExceeded)}}
		}
		return Response{Error: "GUEST_EXEC_START_FAILED"}
	}
	err = cmd.Wait()
	response.Exit = &Exit{PID: uint32(cmd.Process.Pid), Code: cmd.ProcessState.ExitCode(),
		Stdout: string(stdout.bytes), Stderr: string(stderr.bytes), Truncated: stdout.truncated || stderr.truncated}
	switch ctx.Err() {
	case context.DeadlineExceeded:
		response.Exit.TimedOut = true
	case context.Canceled:
		response.Exit.Cancelled = true
	default:
		if errors.Is(err, exec.ErrWaitDelay) {
			response.Exit.Truncated = true
		}
	}
	return response
}

func configureJobGroup() (*os.File, error) {
	return configureLimitedGroup(fixtureMemoryLimit)
}

func configureLimitedGroup(memoryLimit string) (*os.File, error) {
	if err := os.WriteFile(groupPath+"/pids.max", []byte(fixturePIDLimit), 0); err != nil {
		return nil, err
	}
	if err := os.WriteFile(groupPath+"/memory.max", []byte(memoryLimit), 0); err != nil {
		return nil, err
	}
	return os.Open(groupPath)
}

func restrictedCommand(ctx context.Context, c *Command, group *os.File) (*exec.Cmd, *os.File, error) {
	dir, err := os.OpenRoot(Workspace)
	if err != nil {
		return nil, nil, err
	}
	defer dir.Close()
	rel := strings.TrimPrefix(strings.TrimPrefix(c.Directory, Workspace), "/")
	if rel == "" {
		rel = "."
	}
	cwd, err := dir.Open(rel)
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.CommandContext(ctx, c.Executable, c.Args...)
	// 启动前保持 cwd 描述符打开，避免跟随工作盘之外的链接。
	cmd.Dir = fmt.Sprintf("/proc/self/fd/%d", cwd.Fd())
	cmd.Env = []string{"PATH=/usr/local/bin:/usr/bin:/bin", "HOME=/workspace", "TMPDIR=/tmp"}
	for name, value := range c.Env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Credential:  &syscall.Credential{Uid: credential, Gid: credential},
		UseCgroupFD: true, CgroupFD: int(group.Fd()),
	}
	cmd.Cancel = func() error { return os.WriteFile(groupPath+"/cgroup.kill", []byte("1"), 0) }
	cmd.WaitDelay = 500 * time.Millisecond
	return cmd, cwd, nil
}

func cleanupGroup() error {
	if err := os.WriteFile(groupPath+"/cgroup.kill", []byte("1"), 0); err != nil {
		return err
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		for {
			pid, _ := unix.Wait4(-1, nil, unix.WNOHANG, nil)
			if pid <= 0 {
				break
			}
		}
		if err := os.Remove(groupPath); err == nil {
			return nil
		}
		time.Sleep(15 * time.Millisecond)
	}
	return errors.New("guest command cgroup could not be reaped")
}

type boundedOutput struct {
	bytes     []byte
	truncated bool
}

func (out *boundedOutput) Write(p []byte) (int, error) {
	keep := min(len(p), (128<<10)-len(out.bytes))
	out.bytes = append(out.bytes, p[:keep]...)
	out.truncated = out.truncated || keep < len(p)
	return len(p), nil
}

func digest(content []byte) string {
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:])
}

func (a *agent) transfer(req Request, body io.Reader) Response {
	q := req.FileTransfer
	if q == nil || !q.Valid() || req.Incarnation == "" || len(req.Content) != 0 {
		return Response{Error: "INVALID_ARGUMENT"}
	}
	var content []byte
	if q.Tag != "" {
		content = make([]byte, q.Size)
		if _, err := io.ReadFull(body, content); err != nil || digest(content) != q.TransferSHA256 {
			return Response{Error: "INVALID_ARGUMENT"}
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if req.Incarnation != a.ready.Incarnation {
		return Response{Error: "SYNC_CONFLICT"}
	}
	if a.running || a.poisoned || a.snapshotToken != "" || a.shuttingDown {
		return Response{Error: "GUEST_BUSY"}
	}
	if q.Tag != "" {
		a.workspaceUsed = true
		encoded, _ := json.Marshal(q)
		input := sha256.Sum256(encoded)
		if prior, ok := a.receipts[q.Tag]; ok {
			if prior.input != input {
				return Response{Error: "IDEMPOTENCY_CONFLICT"}
			}
			return Response{File: &prior.file}
		}
		if len(a.receipts) >= maxReceipts {
			return Response{Error: "GUEST_FILE_LIMIT"}
		}
		if err := guestarchive.ReplaceGuestFile(a.root, q.Path, content, q.ExpectSHA256, credential); err != nil {
			return fileError(err)
		}
		saved := File{Path: q.Path, Size: q.Size, SHA256: q.TransferSHA256}
		a.receipts[q.Tag] = receipt{input, saved}
		return Response{File: &saved}
	}
	file, err := a.read(q.Path)
	if err != nil {
		return fileError(err)
	}
	start := min(q.Offset, len(file.Content))
	end := min(start+q.Limit, len(file.Content))
	file.Truncated = end < len(file.Content)
	file.Content = file.Content[start:end]
	return Response{File: &file}
}

func (a *agent) read(name string) (File, error) {
	content, err := guestarchive.ReadGuestFile(a.root, name)
	if err != nil {
		return File{}, err
	}
	return File{Path: name, Content: content, SHA256: digest(content), Size: int64(len(content))}, nil
}

func fileError(err error) Response {
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Response{Error: "PROVIDER_NOT_FOUND"}
	case errors.Is(err, guestarchive.ErrFileLimit):
		return Response{Error: "GUEST_FILE_LIMIT"}
	case errors.Is(err, guestarchive.ErrFileConflict):
		return Response{Error: "SYNC_CONFLICT"}
	case errors.Is(err, guestarchive.ErrFileRange):
		return Response{Error: "INVALID_ARGUMENT"}
	default:
		return Response{Error: "GUEST_FILE_UNAVAILABLE"}
	}
}

// artifactRange serves bounded stat and range requests without ever loading
// the complete file into Guest memory.
func (a *agent) artifactRange(req Request) (Response, []byte) {
	q := req.Artifact
	if q == nil || !q.Valid() || req.Incarnation == "" || len(req.Content) != 0 {
		return Response{Error: "INVALID_ARGUMENT"}, nil
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if req.Incarnation != a.ready.Incarnation {
		return Response{Error: "SYNC_CONFLICT"}, nil
	}
	if a.running || a.poisoned || a.snapshotToken != "" || a.shuttingDown {
		return Response{Error: "GUEST_BUSY"}, nil
	}
	if q.Limit == 0 {
		info, err := guestarchive.StatGuestArtifactFile(a.root, q.Path)
		if err != nil {
			return fileError(err), nil
		}
		return Response{Artifact: &guestarchive.ArtifactRangeReceipt{Path: info.Path, Size: info.Size, Version: info.Version}}, nil
	}
	receipt, data, err := guestarchive.ReadGuestArtifactRange(a.root, q.Path, q.Offset, q.Limit, q.Version)
	if err != nil {
		return fileError(err), nil
	}
	return Response{Artifact: &receipt}, data
}

func (a *agent) output(req Request) Response {
	a.mu.Lock()
	defer a.mu.Unlock()
	e := a.executions[req.Tag]
	if e == nil || e.stdout == nil || req.Incarnation != a.ready.Incarnation {
		return Response{Error: "PROVIDER_NOT_FOUND"}
	}
	end := false
	select {
	case <-e.done:
		end = true
	default:
	}
	switch req.Path {
	case "stdout":
		return e.stdout.page(req, end)
	case "stderr":
		return e.stderr.page(req, end)
	}
	return Response{Error: "INVALID_ARGUMENT"}
}
