//go:build linux && runisle_browser_fixture

package nativeguest

import (
	"os"

	"golang.org/x/sys/unix"
)

const (
	fixturePIDLimit    = "256"
	fixtureMemoryLimit = "805306368"
)

func configureExecutionGroup() (*os.File, error) { return configureJobGroup() }

func initializeBrowserFixture() error {
	if err := os.Mkdir("/dev/shm", 0755); err != nil && !os.IsExist(err) {
		return err
	}
	if err := unix.Mount("shm", "/dev/shm", "tmpfs", unix.MS_NODEV|unix.MS_NOSUID|unix.MS_NOEXEC, "mode=1777,size=134217728"); err != nil {
		return err
	}
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	loopback, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, loopback); err != nil {
		return err
	}
	loopback.SetUint16(loopback.Uint16() | unix.IFF_UP)
	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, loopback)
}
