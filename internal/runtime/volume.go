package runtime

import (
	"context"
	"time"
)

const (
	MinVolumeMiB = 64
	MaxVolumeMiB = 8192
)

// VolumeBinding is trusted only on the authenticated Host Agent transport.
// Epoch increases on every new physical attachment, including a reboot.
type VolumeBinding struct {
	TenantID     string `json:"tenant_id"`
	SandboxID    string `json:"sandbox_id"`
	VolumeID     string `json:"volume_id"`
	Epoch        int64  `json:"epoch"`
	SizeMiB      int    `json:"size_mb"`
	FilesystemID string `json:"filesystem_id"`
}

type VolumeRequest struct {
	Action       string
	TenantID     string
	VolumeID     string
	SizeMiB      int
	SourceID     string
	SourceSHA256 string
	FilesystemID string
	Epoch        int64
	ObserveOnly  bool
	NotAfter     time.Time
}

type VolumeReceipt struct {
	VolumeID     string
	SizeMiB      int
	FilesystemID string
	SHA256       string
	Epoch        int64
	OwnerID      string
	// During a launch the journal pins the only disk allowed back from this jail.
	Device, Inode uint64
	UID, GID      uint32
}

type VolumeProvider interface {
	AllowsVolumes() bool
	Volume(context.Context, VolumeRequest) (VolumeReceipt, error)
}
