package runtime

import (
	"context"
	"reflect"
)

type NativeDescription struct {
	Volumes       bool `json:",omitempty"`
	Fingerprint   string
	BuildRef      string
	MarkerSHA256  string
	ResidentPause bool
	GracefulStop  bool     `json:",omitempty"`
	DebugTools    []string `json:",omitempty"`
	FullSnapshot  bool     `json:",omitempty"`
	DiskFork      bool     `json:",omitempty"`
	KernelSHA256  string
	RootFSSHA256  string
	TestCapacity  PrivateTestCapacity
}

func (d NativeDescription) Equal(other NativeDescription) bool {
	// JSON omits empty capability lists, so both empty representations agree.
	if len(d.DebugTools) == 0 && len(other.DebugTools) == 0 {
		d.DebugTools, other.DebugTools = nil, nil
	}
	return reflect.DeepEqual(d, other)
}

type NativeHostStatus struct {
	Agent              string `json:"agent_version"`
	Architecture       string `json:"architecture"`
	Kernel             string `json:"kernel"`
	Firecracker        string `json:"firecracker_version"`
	Jailer             string `json:"jailer_version,omitempty"`
	KVM                bool   `json:"kvm_verified"`
	CPUCount           int    `json:"cpu_count"`
	MemoryMiB          uint64 `json:"memory_mib"`
	AvailableMemoryMiB uint64 `json:"available_memory_mib"`
	DiskAvailable      uint64 `json:"disk_available_bytes"`
	GuestDiskBytes     uint64 `json:"guest_disk_bytes"`
	Slots              int    `json:"guest_slots"`
	ActiveGuests       int    `json:"active_guests"`
	MaxGuestCPU        int    `json:"max_guest_vcpu"`
	MaxGuestMemoryMiB  int    `json:"max_guest_memory_mib"`
	MaxGuestDiskMiB    int    `json:"max_guest_disk_mib"`
	ResidentPause      bool   `json:"resident_pause"`
	GracefulStop       bool   `json:"graceful_stop"`
	FullSnapshot       bool   `json:"full_snapshot"`
	PrivateTestPorts   bool   `json:"private_test_ports"`
}

const (
	NativeDefaultCPU       = 1
	NativeDefaultMemoryMiB = 192
	NativeDefaultDiskMiB   = 512
	NativeMinDiskMiB       = 512
	NativeMaxDiskMiB       = 1048576
	NativeMaxGuests        = 256
	NativeMaxCPUCount      = 8
	NativeMinMemoryMiB     = 128
	NativeMaxMemoryMiB     = 16384
	NativeVMMOverheadMiB   = 192
)

type NativeHostLimits struct {
	MaxGuests   int `json:"max_guests"`
	MaxVCPU     int `json:"max_vcpu"`
	MaxMemoryMB int `json:"max_memory_mb"`
	MaxDiskMB   int `json:"max_disk_mb"`
}

type NativeHostObserver interface {
	ObserveNativeHost(context.Context) (NativeHostStatus, error)
}

type NativeHostConfigurer interface {
	ConfigureNativeHostLimits(context.Context, NativeHostLimits) (NativeHostStatus, error)
}

type NativeHostDescriber interface {
	NativeHostDescription() NativeDescription
}
