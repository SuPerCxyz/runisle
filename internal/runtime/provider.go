package runtime

import (
	"context"
	"errors"
	"io"
	"time"

	"runisle/internal/guestarchive"
	"runisle/internal/guestdebug"
	"runisle/internal/guestpty"
)

const (
	E2BKind          = "e2b_runtime"
	E2BSource        = "08b89af151af03fd58f215de5f776412a35684e8"
	E2BVersion       = "v0.32.0"
	StatusUnverified = "unverified"
)

// Ref joins an upstream ID to RunIsle's durable ownership marker.
type Ref struct {
	ID          string
	CreationKey string
}

type Instance struct {
	Volume            *VolumeBinding `json:",omitempty"`
	ScratchPreserved  bool           `json:",omitempty"`
	ID                string         `json:"provider_sandbox_id"`
	State             string         `json:"provider_state"`
	EnvdVersion       string         `json:"envd_version"`
	CPUCount          int            `json:"vcpu"`
	MemoryMB          int            `json:"memory_mb"`
	EndAt             time.Time
	PausedUntil       *time.Time
	PauseMode         string
	MemoryReady       bool
	Retention         *int64
	WorkspaceRecovery *NativeWorkspaceRecovery `json:",omitempty"`
	GracefulShutdown  bool                     `json:",omitempty"`
}

type CreateRequest struct {
	Config          *GuestConfig   `json:",omitempty"`
	Volume          *VolumeBinding `json:",omitempty"`
	BuildRef        string
	CreationKey     string
	Timeout         time.Duration
	CPUCount        int
	MemoryMB        int
	DiskSizeMB      int `json:"disk_size_mb,omitempty"`
	HardDeadline    time.Time
	NativeWorkspace *NativeWorkspaceOwner `json:",omitempty"`
}

// NativeWorkspaceOwner pins a writable work disk to a control-plane attachment.
// It is used only by the owning Host Agent on its private transport.
type NativeWorkspaceOwner struct {
	TenantID  string `json:"tenant_id"`
	ProjectID string `json:"project_id"`
	SandboxID string `json:"sandbox_id"`
	guestarchive.Binding
}

type NativeWorkspaceRecovery struct {
	ID          string    `json:"asset_id"`
	Size        int64     `json:"size_bytes"`
	PreservedAt time.Time `json:"preserved_at"`
	NativeWorkspaceOwner
}

type NativeDeadlineStopper interface {
	StopAtDeadline(context.Context, Ref) error
}

type GracefulStopper interface {
	AllowsGracefulStop() bool
	GracefulStop(context.Context, Ref) error
}

type Readiness struct {
	Volume            *VolumeBinding `json:",omitempty"`
	GuestAgentReady   bool
	BuildVerified     bool
	GuestAgentVersion string
	GuestAgentSHA256  string
	GuestKernel       string
	PrivateTestPorts  bool
	PTYSupported      bool
	DebugAdapters     []string
}

type Command struct {
	Capture    bool `json:",omitempty"`
	Executable string
	Args       []string
	Directory  string
	Env        map[string]string
	Timeout    time.Duration
	Tag        string
	PTY        *TerminalSize
}

type TerminalSize struct {
	Columns int `json:"cols"`
	Rows    int `json:"rows"`
}

type Exit struct {
	PID       uint32
	Code      int
	Stdout    string
	Stderr    string
	Truncated bool
	TimedOut  bool
	Cancelled bool
}

type GuestFile struct {
	Path      string
	Content   []byte
	SHA256    string
	Size      int64
	Truncated bool
}

type GuestFiles interface {
	ReadFile(context.Context, Ref, string, int, int) (GuestFile, error)
	WriteFile(context.Context, Ref, string, string, *string, []byte) (GuestFile, error)
}

// GuestArtifactReader is optional. A provider that does not implement it, or
// an older Guest that does not advertise Ready.LargeArtifacts, keeps the
// bounded 8 MiB full-read path for small artifacts and rejects larger files.
type GuestArtifactReader interface {
	StatArtifactFile(context.Context, Ref, string) (guestarchive.ArtifactFileInfo, error)
	ReadArtifactRange(context.Context, Ref, string, string, int64, int64, io.Writer) (guestarchive.ArtifactRangeReceipt, error)
}

type WorkspaceImporter interface {
	ImportWorkspace(context.Context, Ref, guestarchive.Receipt, io.Reader) (guestarchive.Receipt, error)
}

type PrivateTestPort struct {
	ID        string
	Port      int
	ExpiresAt time.Time
}

type PrivateTestCapacity struct {
	Guests    int
	VCPUs     int
	MemoryMiB int
}

type PrivateTestPorts interface {
	PrivateTestCapacity() PrivateTestCapacity
	ConfigureTestPort(context.Context, Ref, PrivateTestPort, bool) error
	OpenTestPort(context.Context, Ref, PrivateTestPort, bool) (io.ReadWriteCloser, error)
	StartTestService(context.Context, Ref, Command) error
}

type WorkspaceExporter interface {
	ExportWorkspace(context.Context, Ref, guestarchive.Binding, []string, io.Writer) (guestarchive.Receipt, error)
}

type WorkspaceCheckpointExporter interface {
	ExportWorkspaceCheckpoint(context.Context, Ref, guestarchive.Binding, guestarchive.CheckpointSelection, io.Writer) (guestarchive.Receipt, error)
}

func GuestWorkspaceAvailable(provider Provider) bool {
	capability, configured := provider.(interface{ AllowsGuestWorkspace() bool })
	return !configured || capability.AllowsGuestWorkspace()
}

type ResidentLifecycle interface {
	AllowsResidentPause() bool
	SetResidentPause(context.Context, Ref, bool) error
}

type E2BRunningDeadline interface {
	SetRunningDeadline(context.Context, Ref, time.Time) (Instance, error)
}

type E2BLifecycle interface {
	HibernateMemory(context.Context, Ref) (Instance, error)
	ResumeMemory(context.Context, Ref, time.Time) (Instance, error)
	ShortenDeadline(context.Context, Ref, time.Time) (Instance, error)
	SetPausedRetention(context.Context, Ref, *int64) (Instance, error)
}

type NativeSnapshotLifecycle interface {
	AllowsFullSnapshot() bool
	Hibernate(context.Context, Ref, string) (NativeSnapshot, error)
	GetSnapshot(context.Context, Ref, string) (NativeSnapshot, error)
	RestoreSnapshot(context.Context, string, CreateRequest) (Instance, error)
}

// DiskForkSource contains only owned identifiers and a sealed file digest. Host
// paths are never supplied by a caller or copied from an operation payload.
type DiskForkSource struct {
	Ref        Ref
	SnapshotID string
	WorkDisk   SnapshotArtifact
	Retained   bool
}

type DiskForkProvider interface {
	AllowsDiskFork() bool
	ForkDisk(context.Context, DiskForkSource, CreateRequest) (Instance, error)
}

type NativeCaptureLifecycle interface {
	CaptureSnapshot(context.Context, Ref, string) (NativeSnapshot, error)
	GetCapturedSnapshot(context.Context, Ref, string) (NativeSnapshot, error)
}

type DebugProvider interface {
	DebugAdapters() []string
	GuestDebug(context.Context, Ref, guestdebug.Request) (guestdebug.View, error)
}

type PTYProvider interface {
	GuestPTY(context.Context, Ref, guestpty.Request) (guestpty.State, error)
}

type Provider interface {
	Kind() string
	Fingerprint() string
	VerifyScope(context.Context) error
	Create(context.Context, CreateRequest) (Instance, error)
	FindCreation(context.Context, string) (Instance, error)
	Get(context.Context, Ref) (Instance, error)
	Connect(context.Context, Ref, time.Duration) (Instance, error)
	Kill(context.Context, Ref) error
	Probe(context.Context, Ref, string) (Readiness, error)
	Exec(context.Context, Ref, Command) (Exit, error)
	ReconnectExec(context.Context, Ref, string) (Exit, error)
	TerminateExec(context.Context, Ref, string) error
}

type Error struct {
	Code          string
	Message       string
	Status        int
	Uncertain     bool
	NotDispatched bool
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

func IsMissing(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && failure.Code == "PROVIDER_NOT_FOUND"
}

func IsUncertain(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && failure.Uncertain
}

func WasNotDispatched(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && failure.NotDispatched
}
