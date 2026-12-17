package nativeguest

import (
	"errors"

	"golang.org/x/sys/unix"
)

// Debugpy uses internal TCP only for its adapter and the owned debuggee.
func enableDebugLoopback() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	request, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}
	if err = unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, request); err != nil {
		return err
	}
	if request.Uint16()&unix.IFF_UP != 0 {
		return nil
	}
	request.SetUint16(request.Uint16() | unix.IFF_UP)
	if err = unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, request); err != nil {
		return err
	}
	return errors.Join(unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, request), requireLoopbackUp(request.Uint16()))
}

func requireLoopbackUp(flags uint16) error {
	if flags&unix.IFF_UP == 0 {
		return errors.New("Guest loopback has no verified link")
	}
	return nil
}
