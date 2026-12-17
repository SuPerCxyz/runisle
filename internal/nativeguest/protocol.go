package nativeguest

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"time"

	"runisle/internal/guestarchive"
	"runisle/internal/guestdebug"
	"runisle/internal/guestpreview"
	"runisle/internal/guestpty"
)

const (
	ShutdownV1      = "shutdown-receipt-v1"
	ArtifactRangeV1 = "artifact-range-v1"
	Port            = 1024
	Version         = "runisle-guest/1"
	Workspace       = "/workspace"
	MaxFile         = 1 << 20
	MaxFrame        = 2 << 20
	MaxProgram      = 256 << 10
	ArchiveTimeout  = 55 * time.Second
	archiveChunk    = 64 << 10
)

type ArchiveExport struct {
	Binding    guestarchive.Binding
	Paths      []string
	Checkpoint *guestarchive.CheckpointSelection `json:",omitempty"`
}

type Command struct {
	Executable string
	Args       []string
	Directory  string
	Env        map[string]string
	Timeout    time.Duration
}

type Request struct {
	FileTransfer   *guestarchive.FileRequest          `json:",omitempty"`
	Artifact       *guestarchive.ArtifactRangeRequest `json:",omitempty"`
	Preview        *guestpreview.Request              `json:",omitempty"`
	Directory      *guestarchive.DirectoryRequest     `json:",omitempty"`
	Action         string
	Tag            string
	Command        *Command
	Path           string
	Content        []byte
	ExpectedSHA256 *string
	Offset         int
	Limit          int
	Import         *guestarchive.Receipt `json:",omitempty"`
	Export         *ArchiveExport        `json:",omitempty"`
	Incarnation    string                `json:",omitempty"`
	TestPort       *TestPort             `json:",omitempty"`
	PTY            *guestpty.Request     `json:",omitempty"`
	Debug          *guestdebug.Request   `json:",omitempty"`
}

type TestPort struct {
	ID        string
	Port      int
	ExpiresAt time.Time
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

type Ready struct {
	ShutdownProtocol string `json:",omitempty"`
	VolumeID         string `json:",omitempty"`
	VolumeMiB        int    `json:",omitempty"`
	VolumeEpoch      int64  `json:",omitempty"`
	ProtectedFiles   bool   `json:",omitempty"`
	Version          string
	Incarnation      string
	Kernel           string
	MarkerSHA256     string
	AgentSHA256      string
	Quiesced         bool     `json:",omitempty"`
	PrivateTestPorts bool     `json:",omitempty"`
	PTYSupported     bool     `json:",omitempty"`
	LargeArtifacts   bool     `json:",omitempty"`
	DebugAdapters    []string `json:",omitempty"`
}

type File struct {
	Path      string
	Content   []byte
	SHA256    string
	Size      int64
	Truncated bool
}

type Process struct {
	PID         int    `json:"pid"`
	State       string `json:"state"`
	ExecutionID string `json:"execution_id,omitempty"`
}

type Metrics struct {
	ObservedAt  time.Time `json:"observed_at"`
	CPUPercent  *float64  `json:"cpu_percent"`
	MemoryBytes uint64    `json:"memory_bytes"`
	DiskBytes   uint64    `json:"disk_used_bytes"`
}

type Inspection struct {
	Processes []Process
	Metrics   *Metrics
}

type Response struct {
	Output            *Output                       `json:",omitempty"`
	ShutdownChallenge string                        `json:",omitempty"`
	Isolated          bool                          `json:",omitempty"`
	Page              *guestpreview.Page            `json:",omitempty"`
	Inspection        *Inspection                   `json:",omitempty"`
	Directory         *guestarchive.DirectoryResult `json:",omitempty"`
	Error             string
	Exit              *Exit
	Ready             *Ready
	File              *File
	Artifact          *guestarchive.ArtifactRangeReceipt `json:",omitempty"`
	Archive           *guestarchive.Receipt              `json:",omitempty"`
	PTY               *guestpty.State                    `json:",omitempty"`
	Debug             *guestdebug.View                   `json:",omitempty"`
}

type ArchiveWriter struct{ io.Writer }

func (w ArchiveWriter) Write(data []byte) (int, error) {
	var length [4]byte
	var written int
	for len(data) > 0 {
		chunk := min(len(data), archiveChunk)
		binary.BigEndian.PutUint32(length[:], uint32(chunk))
		if _, err := w.Writer.Write(length[:]); err != nil {
			return written, err
		}
		n, err := w.Writer.Write(data[:chunk])
		written += n
		if err != nil {
			return written, err
		}
		if n != chunk {
			return written, io.ErrShortWrite
		}
		data = data[chunk:]
	}
	return written, nil
}

func (w ArchiveWriter) End() error {
	var length [4]byte
	_, err := w.Writer.Write(length[:])
	return err
}

func ReceiveArchive(reader io.Reader, output io.Writer) (int64, string, error) {
	var length [4]byte
	var size int64
	hash := sha256.New()
	writer := io.MultiWriter(output, hash)
	for {
		if _, err := io.ReadFull(reader, length[:]); err != nil {
			return 0, "", err
		}
		chunk := int64(binary.BigEndian.Uint32(length[:]))
		if chunk == 0 {
			return size, hex.EncodeToString(hash.Sum(nil)), nil
		}
		if chunk > archiveChunk || chunk > guestarchive.MaxSize-size {
			return 0, "", guestarchive.ErrInvalid
		}
		if _, err := io.CopyN(writer, reader, chunk); err != nil {
			return 0, "", err
		}
		size += chunk
	}
}

// A tagged shutdown also requires a final Host acknowledgment on the same connection.
func ReadFrame(reader *bufio.Reader, dst any, limit int) error {
	var frame []byte
	for {
		part, err := reader.ReadSlice('\n')
		if len(frame)+len(part) > limit {
			return errors.New("native RPC frame exceeds limit")
		}
		frame = append(frame, part...)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return err
		}
		break
	}
	decoder := json.NewDecoder(bytes.NewReader(frame))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(dst); err != nil {
		return err
	}
	var extra any
	if !errors.Is(decoder.Decode(&extra), io.EOF) {
		return errors.New("more than one JSON value in native RPC frame")
	}
	return nil
}
