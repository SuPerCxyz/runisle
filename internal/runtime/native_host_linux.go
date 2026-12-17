package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"runisle/internal/guestarchive"
	"runisle/internal/guestdebug"
	"runisle/internal/guestpreview"
	"runisle/internal/guestpty"
	"runisle/internal/nativeguest"
)

type nativeHostOwner struct {
	ExpectedDescription NativeDescription `json:",omitzero"`
}

func (n *Native) matchesHost(owner nativeHostOwner) bool {
	return owner.ExpectedDescription.Equal(n.NativeHostDescription())
}

type nativeRequest struct {
	Reclaim   *SnapshotReclaim               `json:",omitempty"`
	Config    *GuestConfig                   `json:",omitempty"`
	Image     *ImageRequest                  `json:",omitempty"`
	Volume    *VolumeRequest                 `json:",omitempty"`
	Preview   *guestpreview.Request          `json:",omitempty"`
	Directory *guestarchive.DirectoryRequest `json:",omitempty"`
	Limits    *NativeHostLimits              `json:",omitempty"`
	nativeHostOwner
	Action            string
	Ref               Ref
	Create            CreateRequest
	Fork              *DiskForkSource `json:",omitempty"`
	Command           Command
	MarkerSHA256      string
	Tag               string
	Pause             bool
	Path              string
	Offset            int
	Limit             int
	Content           []byte
	ExpectedSHA256    *string
	SnapshotID        string              `json:",omitempty"`
	TestPort          *PrivateTestPort    `json:",omitempty"`
	AcceptTestPort    bool                `json:",omitempty"`
	PreserveWorkspace bool                `json:",omitempty"`
	PTY               *guestpty.Request   `json:",omitempty"`
	Debug             *guestdebug.Request `json:",omitempty"`
}

type nativeResponse struct {
	Output      *nativeguest.Output           `json:",omitempty"`
	Image       *ImageReceipt                 `json:",omitempty"`
	Volume      *VolumeReceipt                `json:",omitempty"`
	Isolated    bool                          `json:",omitempty"`
	Page        *guestpreview.Page            `json:",omitempty"`
	Inspection  *nativeguest.Inspection       `json:",omitempty"`
	Directory   *guestarchive.DirectoryResult `json:",omitempty"`
	Description NativeDescription
	Instance    Instance
	Readiness   Readiness
	Exit        Exit
	File        GuestFile
	Snapshot    *NativeSnapshot   `json:",omitempty"`
	PTY         *guestpty.State   `json:",omitempty"`
	Debug       *guestdebug.View  `json:",omitempty"`
	HostStatus  *NativeHostStatus `json:",omitempty"`
	Error       *Error
}

// ServeHost exposes the isolated Host Agent to exactly one local service UID.
// The API and Vsock sockets of individual VMs remain private to the host.
func (n *Native) ServeHost(ctx context.Context, socket string, clientUID, clientGID int) error {
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket || clientUID <= 0 || clientGID <= 0 {
		return errors.New("Native control socket requires an absolute path and an explicit client UID/GID")
	}
	parent, err := os.Lstat(filepath.Dir(socket))
	if err != nil || !parent.IsDir() || parent.Mode().Perm()&0022 != 0 ||
		parent.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("Native control socket requires a private, Host Agent-owned directory")
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		return err
	}
	defer listener.Close()
	if os.Geteuid() == 0 {
		if err := os.Chown(socket, 0, clientGID); err != nil {
			return err
		}
	}
	if err := os.Chmod(socket, 0660); err != nil {
		return err
	}
	type allowedKey struct{}
	slots := make(chan struct{}, 64)
	srv := &http.Server{
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       5 * time.Second,
		IdleTimeout:       10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			uid, err := nativePeerUID(conn)
			return context.WithValue(ctx, allowedKey{}, err == nil && uid == uint32(clientUID))
		},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Context().Value(allowedKey{}) != true {
				http.Error(w, "forbidden", http.StatusForbidden)
				return
			}
			if r.Method != http.MethodPost || (r.URL.Path != "/rpc" && r.URL.Path != "/file-transfer" && r.URL.Path != "/artifact-range" && r.URL.Path != "/archive" && r.URL.Path != "/test-port") {
				http.NotFound(w, r)
				return
			}
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			default:
				http.Error(w, "busy", http.StatusServiceUnavailable)
				return
			}
			if r.URL.Path == "/file-transfer" {
				n.serveFileTransfer(w, r)
				return
			}
			if r.URL.Path == "/artifact-range" {
				n.serveArtifactRange(w, r)
				return
			}
			if r.URL.Path == "/archive" {
				n.serveArchive(w, r)
				return
			}
			if r.URL.Path == "/test-port" {
				n.serveTestPort(ctx, w, r)
				return
			}
			body := http.MaxBytesReader(w, r.Body, nativeguest.MaxFrame)
			decoder := json.NewDecoder(body)
			decoder.DisallowUnknownFields()
			var request nativeRequest
			var extra any
			if err := decoder.Decode(&request); err != nil || !errors.Is(decoder.Decode(&extra), io.EOF) {
				http.Error(w, "invalid Native RPC request", http.StatusBadRequest)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			operationContext := r.Context()
			if request.Action == "hibernate" || request.Action == "restore_snapshot" || request.Action == "capture_snapshot" {
				// These operations keep a durable receipt when a worker's connection disappears.
				operationContext = ctx
			}
			_ = json.NewEncoder(w).Encode(n.handleHost(operationContext, request))
		}),
	}
	stop := context.AfterFunc(ctx, func() { _ = srv.Close() })
	defer stop()
	if err := srv.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// TrustedImageBuilder accepts only a privileged local supervisor or an
// operator-managed socket running as the same service account.
func TrustedImageBuilder(conn net.Conn) bool {
	uid, err := nativePeerUID(conn)
	return err == nil && (uid == 0 || int(uid) == os.Geteuid())
}

func nativePeerUID(conn net.Conn) (uint32, error) {
	unixConn, ok := conn.(*net.UnixConn)
	if !ok {
		return 0, errors.New("Native host requires a Unix peer")
	}
	raw, err := unixConn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var credential *unix.Ucred
	var credentialErr error
	if err := raw.Control(func(fd uintptr) {
		credential, credentialErr = unix.GetsockoptUcred(int(fd), unix.SOL_SOCKET, unix.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if credentialErr != nil {
		return 0, credentialErr
	}
	return credential.Uid, nil
}

func (n *Native) handleHost(ctx context.Context, r nativeRequest) nativeResponse {
	if r.Action != "describe" && !n.matchesHost(r.nativeHostOwner) {
		return nativeResponse{Error: nativeProblem("RUNTIME_OWNER_MISMATCH", "The Native request does not match the owning Host Agent and build.", 409)}
	}
	limit := 25 * time.Second
	// Private image disks may need to copy and hash up to 8 GiB before boot.
	// createImage still applies the sandbox's own timeout and hard deadline.
	if r.Action == "create" && r.Create.BuildRef != n.build {
		if _, ok := n.revision(r.Create.BuildRef); ok {
			limit = 2 * time.Minute
		}
	}
	if r.Action == "image_build" || r.Action == "image_revalidate" {
		limit = 20 * time.Minute
	}
	if r.Action == "exec" && r.Command.Timeout > 0 && r.Command.Timeout <= 24*time.Hour {
		limit = r.Command.Timeout + time.Second
	}
	if r.Action == "reclaim_snapshot" || r.Action == "volume" || r.Action == "fork_disk" || r.Action == "hibernate" || r.Action == "restore_snapshot" || r.Action == "get_snapshot" || r.Action == "capture_snapshot" || r.Action == "get_captured_snapshot" {
		limit = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var response nativeResponse
	var err error
	switch r.Action {
	case "image_build", "image_lookup", "image_release", "image_revalidate":
		response.Image, err = n.imageRequest(ctx, r.Action, r.Image)
	case "volume":
		if r.Volume == nil {
			err = volumeError()
			break
		}
		var receipt VolumeReceipt
		receipt, err = n.Volume(ctx, *r.Volume)
		response.Volume = &receipt
	case "status":
		status, failure := n.ObserveNativeHost(ctx)
		err = failure
		response.HostStatus = &status
		response.Description = n.NativeHostDescription()
	case "describe":
		err = n.VerifyScope(ctx)
		response.Description = n.NativeHostDescription()
	case "configure_limits":
		if r.Limits == nil {
			err = nativeProblem("INVALID_ARGUMENT", "Native host limits are required.", 400)
		} else {
			var status NativeHostStatus
			status, err = n.ConfigureNativeHostLimits(ctx, *r.Limits)
			if err == nil {
				response.HostStatus = &status
			}
		}
		response.Description = n.NativeHostDescription()
	case "create":
		response.Instance, err = n.Create(ctx, r.Create)
	case "fork_disk":
		if r.Fork == nil {
			err = nativeProblem("INVALID_ARGUMENT", "A verified snapshot is required.", 400)
		} else {
			response.Instance, err = n.ForkDisk(ctx, *r.Fork, r.Create)
		}
	case "find":
		response.Instance, err = n.FindCreation(ctx, r.Ref.CreationKey)
	case "get":
		response.Instance, err = n.Get(ctx, r.Ref)
	case "connect":
		response.Instance, err = n.Connect(ctx, r.Ref, 0)
	case "kill":
		err = n.stop(ctx, r.Ref, r.PreserveWorkspace)
	case "graceful_stop":
		err = n.GracefulStop(ctx, r.Ref)
	case "probe":
		response.Readiness, err = n.Probe(ctx, r.Ref, r.MarkerSHA256)
	case "exec_output":
		var output nativeguest.Output
		output, err = n.ExecutionOutput(ctx, r.Ref, r.Tag, r.Path, r.Offset)
		if err == nil {
			response.Output = &output
		}
	case "exec":
		response.Exit, err = n.Exec(ctx, r.Ref, r.Command)
	case "result":
		response.Exit, err = n.ReconnectExec(ctx, r.Ref, r.Tag)
	case "cancel":
		err = n.TerminateExec(ctx, r.Ref, r.Tag)
	case "pause":
		err = n.SetResidentPause(ctx, r.Ref, r.Pause)
	case "hibernate":
		var snapshot NativeSnapshot
		snapshot, err = n.Hibernate(ctx, r.Ref, r.SnapshotID)
		if err == nil {
			response.Snapshot = &snapshot
		}
	case "reclaim_snapshot":
		if r.Reclaim == nil {
			err = nativeProblem("INVALID_ARGUMENT", "A reclamation receipt is required.", 400)
			break
		}
		err = n.ReclaimSnapshot(ctx, *r.Reclaim)
		if err == nil {
			response.Snapshot = &r.Reclaim.Manifest
		}
	case "get_snapshot":
		var snapshot NativeSnapshot
		snapshot, err = n.GetSnapshot(ctx, r.Ref, r.SnapshotID)
		if err == nil {
			response.Snapshot = &snapshot
		}
	case "capture_snapshot", "get_captured_snapshot":
		var snapshot NativeSnapshot
		if r.Action == "capture_snapshot" {
			snapshot, err = n.CaptureSnapshot(ctx, r.Ref, r.SnapshotID)
		} else {
			snapshot, err = n.GetCapturedSnapshot(ctx, r.Ref, r.SnapshotID)
		}
		if err == nil {
			response.Snapshot = &snapshot
		}
	case "restore_snapshot":
		response.Instance, err = n.RestoreSnapshot(ctx, r.SnapshotID, r.Create)
	case "apply_guest_config":
		if r.Config == nil {
			err = badGuestConfig()
		} else {
			err = n.ApplyGuestConfig(ctx, r.Ref, *r.Config)
		}
	case "network":
		err = n.VerifyIsolation(ctx, r.Ref)
		response.Isolated = err == nil
	case "preview":
		err = nativeProblem("FEATURE_DISABLED", "Guest ingress has been retired.", 410)
	case "processes", "metrics":
		var report nativeguest.Inspection
		report, err = n.InspectGuest(ctx, r.Ref, r.Action)
		if err == nil {
			response.Inspection = &report
		}
	case "directory":
		if r.Directory == nil {
			err = nativeProblem("INVALID_ARGUMENT", "A directory request is required.", 400)
		} else {
			var result guestarchive.DirectoryResult
			result, err = n.GuestDirectory(ctx, r.Ref, *r.Directory)
			if err == nil {
				response.Directory = &result
			}
		}
	case "debug":
		if r.Debug == nil {
			err = nativeProblem("INVALID_ARGUMENT", "A debug request is required.", 400)
		} else {
			var view guestdebug.View
			view, err = n.GuestDebug(ctx, r.Ref, *r.Debug)
			if err == nil {
				response.Debug = &view
			}
		}
	case "pty":
		if r.PTY == nil {
			err = nativeProblem("INVALID_ARGUMENT", "A terminal request is required.", 400)
		} else {
			var state guestpty.State
			state, err = n.GuestPTY(ctx, r.Ref, *r.PTY)
			if err == nil {
				response.PTY = &state
			}
		}
	case "test_port_configure":
		if r.TestPort == nil {
			err = nativeProblem("INVALID_ARGUMENT", "A private test port descriptor is required.", 400)
		} else {
			err = n.ConfigureTestPort(ctx, r.Ref, *r.TestPort, r.AcceptTestPort)
		}
	case "test_service_start":
		err = n.StartTestService(ctx, r.Ref, r.Command)
	default:
		err = nativeProblem("INVALID_ARGUMENT", "Unknown Native Host Agent operation.", 400)
	}
	if err != nil && !errors.As(err, &response.Error) {
		response.Error = nativeUnknown()
	}
	return response
}

type NativeClient struct {
	transport *http.Transport
	info      NativeDescription
}

func NewNativeClient(ctx context.Context, socket string) (*NativeClient, NativeDescription, error) {
	return newNativeClient(ctx, socket, 0)
}

func newNativeClient(ctx context.Context, socket string, expectedUID uint32) (*NativeClient, NativeDescription, error) {
	c, err := connectNativeSocket(socket, expectedUID)
	if err != nil {
		return nil, NativeDescription{}, err
	}
	response, err := c.call(ctx, nativeRequest{Action: "describe"})
	if err != nil {
		return nil, NativeDescription{}, err
	}
	c.info = response.Description
	if !validNativeDescription(c.info) {
		return nil, NativeDescription{}, nativeUnknown()
	}
	return c, c.info, nil
}

func NewKnownNativeClient(socket string, verified NativeDescription) (*NativeClient, error) {
	if !validNativeDescription(verified) {
		return nil, nativeUnknown()
	}
	client, err := connectNativeSocket(socket, 0)
	if err == nil {
		client.info = verified
	}
	return client, err
}

func validNativeDescription(info NativeDescription) bool {
	return nativeDigest.MatchString(info.Fingerprint) && ValidNativeBuildRef(info.BuildRef) &&
		nativeDigest.MatchString(info.MarkerSHA256) && nativeDigest.MatchString(info.KernelSHA256) && nativeDigest.MatchString(info.RootFSSHA256)
}

func connectNativeSocket(socket string, expectedUID uint32) (*NativeClient, error) {
	if !filepath.IsAbs(socket) || filepath.Clean(socket) != socket {
		return nil, errors.New("Native control socket must be an absolute path")
	}
	return &NativeClient{transport: &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
		if err != nil {
			return nil, err
		}
		uid, err := nativePeerUID(conn)
		if err != nil || uid != expectedUID {
			conn.Close()
			return nil, errors.New("Native Host Agent peer ownership does not match")
		}
		return conn, nil
	}}}, nil
}

func (c *NativeClient) NativeHostDescription() NativeDescription {
	return c.info
}

func (c *NativeClient) owner() nativeHostOwner {
	return nativeHostOwner{ExpectedDescription: c.info}
}

func (c *NativeClient) call(ctx context.Context, request nativeRequest) (nativeResponse, error) {
	var response nativeResponse
	if request.Action != "describe" {
		request.nativeHostOwner = c.owner()
	}
	body, err := json.Marshal(request)
	if err != nil || len(body) > nativeguest.MaxFrame {
		return response, nativeProblem("INVALID_ARGUMENT", "Native Host Agent request exceeds the wire limit.", 400)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://native-host/rpc", bytes.NewReader(body))
	if err != nil {
		return response, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return response, nativeUnknown()
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return response, nativeUnknown()
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, nativeguest.MaxFrame+1)).Decode(&response); err != nil {
		return response, nativeUnknown()
	}
	if response.Error != nil {
		return response, response.Error
	}
	return response, nil
}

func (c *NativeClient) Kind() string              { return NativeKind }
func (c *NativeClient) Fingerprint() string       { return c.info.Fingerprint }
func (c *NativeClient) AllowsResidentPause() bool { return c.info.ResidentPause }
func (c *NativeClient) AllowsFullSnapshot() bool  { return c.info.FullSnapshot }
func (c *NativeClient) AllowsDiskFork() bool      { return c.info.FullSnapshot && c.info.DiskFork }

func (c *NativeClient) ForkDisk(ctx context.Context, source DiskForkSource, input CreateRequest) (Instance, error) {
	if !c.AllowsDiskFork() {
		return Instance{}, &Error{Code: "UNSUPPORTED_CAPABILITY", Message: "This host does not support cold disk clones.", Status: 422, NotDispatched: true}
	}
	response, err := c.call(ctx, nativeRequest{Action: "fork_disk", Fork: &source, Create: input})
	if err == nil && (response.Instance.ID != input.CreationKey || response.Instance.ID == source.Ref.ID) {
		return Instance{}, nativeUnknown()
	}
	return response.Instance, err
}

func (c *NativeClient) Hibernate(ctx context.Context, ref Ref, id string) (NativeSnapshot, error) {
	return c.snapshot(ctx, "hibernate", ref, id)
}

func (c *NativeClient) GetSnapshot(ctx context.Context, ref Ref, id string) (NativeSnapshot, error) {
	return c.snapshot(ctx, "get_snapshot", ref, id)
}

func (c *NativeClient) CaptureSnapshot(ctx context.Context, ref Ref, id string) (NativeSnapshot, error) {
	return c.snapshot(ctx, "capture_snapshot", ref, id)
}

func (c *NativeClient) GetCapturedSnapshot(ctx context.Context, ref Ref, id string) (NativeSnapshot, error) {
	return c.snapshot(ctx, "get_captured_snapshot", ref, id)
}

func (c *NativeClient) snapshot(ctx context.Context, action string, ref Ref, id string) (NativeSnapshot, error) {
	response, err := c.call(ctx, nativeRequest{Action: action, Ref: ref, SnapshotID: id})
	if err != nil {
		return NativeSnapshot{}, err
	}
	if response.Snapshot == nil || response.Snapshot.ID != id || response.Snapshot.Source != ref {
		return NativeSnapshot{}, nativeUnknown()
	}
	return *response.Snapshot, nil
}

func (c *NativeClient) RestoreSnapshot(ctx context.Context, id string, input CreateRequest) (Instance, error) {
	response, err := c.call(ctx, nativeRequest{Action: "restore_snapshot", SnapshotID: id, Create: input})
	return response.Instance, err
}

func (c *NativeClient) VerifyScope(ctx context.Context) error {
	response, err := c.call(ctx, nativeRequest{Action: "describe"})
	if err == nil && !response.Description.Equal(c.info) {
		return nativeUnknown()
	}
	return err
}

func (c *NativeClient) Create(ctx context.Context, input CreateRequest) (Instance, error) {
	r, err := c.call(ctx, nativeRequest{Action: "create", Create: input})
	return r.Instance, err
}

func (c *NativeClient) FindCreation(ctx context.Context, key string) (Instance, error) {
	r, err := c.call(ctx, nativeRequest{Action: "find", Ref: Ref{CreationKey: key}})
	return r.Instance, err
}

func (c *NativeClient) Get(ctx context.Context, ref Ref) (Instance, error) {
	r, err := c.call(ctx, nativeRequest{Action: "get", Ref: ref})
	return r.Instance, err
}

func (c *NativeClient) Connect(ctx context.Context, ref Ref, _ time.Duration) (Instance, error) {
	r, err := c.call(ctx, nativeRequest{Action: "connect", Ref: ref})
	return r.Instance, err
}

func (c *NativeClient) Kill(ctx context.Context, ref Ref) error {
	_, err := c.call(ctx, nativeRequest{Action: "kill", Ref: ref})
	return err
}

func (c *NativeClient) AllowsGracefulStop() bool { return c.info.GracefulStop }

func (c *NativeClient) GracefulStop(ctx context.Context, ref Ref) error {
	_, err := c.call(ctx, nativeRequest{Action: "graceful_stop", Ref: ref})
	return err
}

func (c *NativeClient) StopAtDeadline(ctx context.Context, ref Ref) error {
	_, err := c.call(ctx, nativeRequest{Action: "kill", Ref: ref, PreserveWorkspace: true})
	return err
}

func (c *NativeClient) Probe(ctx context.Context, ref Ref, marker string) (Readiness, error) {
	r, err := c.call(ctx, nativeRequest{Action: "probe", Ref: ref, MarkerSHA256: marker})
	return r.Readiness, err
}

func (c *NativeClient) Exec(ctx context.Context, ref Ref, command Command) (Exit, error) {
	r, err := c.call(ctx, nativeRequest{Action: "exec", Ref: ref, Command: command})
	return r.Exit, err
}

func (c *NativeClient) ReconnectExec(ctx context.Context, ref Ref, tag string) (Exit, error) {
	r, err := c.call(ctx, nativeRequest{Action: "result", Ref: ref, Tag: tag})
	return r.Exit, err
}

func (c *NativeClient) TerminateExec(ctx context.Context, ref Ref, tag string) error {
	_, err := c.call(ctx, nativeRequest{Action: "cancel", Ref: ref, Tag: tag})
	return err
}

func (c *NativeClient) SetResidentPause(ctx context.Context, ref Ref, paused bool) error {
	_, err := c.call(ctx, nativeRequest{Action: "pause", Ref: ref, Pause: paused})
	return err
}
