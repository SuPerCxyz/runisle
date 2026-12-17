package platform

import (
	"runisle/internal/runtime"
	"testing"
)

func TestNativeCapacityIncludesUnobservedCopies(t *testing.T) {
	const disk = 700 << 20
	host := NativeHost{
		Status: runtime.NativeHostStatus{
			Slots: 4, MemoryMiB: 4096, AvailableMemoryMiB: 2048, MaxGuestDiskMiB: 8192,
			GuestDiskBytes: disk, DiskAvailable: 2 * disk,
		},
		Reserved: 1, ReservedMemoryMiB: 704, pending: 1, pendingMemoryMiB: 704,
	}
	if !host.hasCapacity(512) {
		t.Fatal("two complete copies fit")
	}
	host.Status.DiskAvailable--
	if host.hasCapacity(512) {
		t.Fatal("the other pending copy must consume disk before the next heartbeat")
	}
	host.pending, host.pendingMemoryMiB = 0, 0
	if !host.hasCapacity(512) {
		t.Fatal("already materialized disks must not be counted twice")
	}
	host.Status.AvailableMemoryMiB = 703
	if host.hasCapacity(512) {
		t.Fatal("Guest memory must include the VMM allowance")
	}
	host.Status.AvailableMemoryMiB = 1024
	host.Status.ActiveGuests = host.Status.Slots
	if host.hasCapacity(512) {
		t.Fatal("the measured occupancy must take precedence over fewer reservations")
	}
}

func TestNativeGuestDiskAccounting(t *testing.T) {
	const base = uint64(700) << 20
	if got := nativeGuestDiskBytes(base, 512); got != base {
		t.Fatalf("default disk mismatch: %d", got)
	}
	if got := nativeGuestDiskBytes(base, 0); got != base {
		t.Fatalf("omitted disk mismatch: %d", got)
	}
	larger := nativeGuestDiskBytes(base, 1024)
	if larger != base+(512<<20) {
		t.Fatalf("larger disk mismatch: %d", larger)
	}
	host := NativeHost{
		Status: runtime.NativeHostStatus{Slots: 4, MemoryMiB: 4096, AvailableMemoryMiB: 4096, MaxGuestDiskMiB: 2048,
			GuestDiskBytes: base, DiskAvailable: larger - 1},
	}
	if host.hasGuestCapacity(1, 512, 1024) {
		t.Fatal("requested work disk exceeded available capacity")
	}
	if !host.hasGuestCapacity(1, 512, 512) {
		t.Fatal("default work disk should fit")
	}
	host.Status.DiskAvailable = larger
	if !host.hasGuestCapacity(1, 512, 1024) {
		t.Fatal("exact work disk capacity was rejected")
	}
	host.pending, host.pendingDiskBytes = 1, larger
	host.Status.DiskAvailable = larger + base
	if !host.hasGuestCapacity(1, 512, 512) {
		t.Fatal("pending disk reservation was not counted")
	}
	host.Status.DiskAvailable--
	if host.hasGuestCapacity(1, 512, 512) {
		t.Fatal("disk capacity was admitted without its pending reservation")
	}
}

func TestNativeFactoryDiskBudget(t *testing.T) {
	const base = 1330 << 20
	const image = 5 << 30
	const pendingImage = 16 << 20
	const required = 2*base + pendingImage + image + vmHostDiskFloor
	host := NativeHost{Status: runtime.NativeHostStatus{Slots: 2, MemoryMiB: 4096, AvailableMemoryMiB: 2048, GuestDiskBytes: base}, pending: 1, pendingDiskBytes: base + pendingImage}
	for _, free := range []uint64{0, required - 1, required, required + 1} {
		h := host
		h.Status.DiskAvailable = free
		h.budgetFactoryGuest(image)
		if h.hasCapacity(512) != (free > required) {
			t.Fatalf("wrong staging decision for %d", free)
		}
	}
	host.pending = 0
	host.pendingDiskBytes = 0
	host.Reserved = 1
	host.Status.DiskAvailable = base + image + vmHostDiskFloor + 1
	host.budgetFactoryGuest(image)
	if !host.hasCapacity(512) {
		t.Fatal("materialized guest charged twice")
	}
}

func TestVMUploadDiskBudget(t *testing.T) {
	const pending = 40 << 20
	const reservation = 3*(2<<30) + (15 << 20)
	const minimum = reservation + pending + (1536 << 20)
	if vmUploadBudget(minimum, pending) >= reservation || vmUploadBudget(minimum+1, pending) != reservation {
		t.Fatal("must leave strictly more than Host and build reserve")
	}
}
