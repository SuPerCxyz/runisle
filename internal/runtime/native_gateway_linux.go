package runtime

import (
	"context"
	"fmt"
	"net"
	"os"
	"os/exec"
	goruntime "runtime"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

const (
	guestMAC  = "02:00:00:00:00:02"
	tapDevice = "ri0"
	gatewayIP = "192.0.2.1"
	guestIP   = "192.0.2.2"
)

type nativeGateway struct {
	ns, tun    *os.File
	check      net.PacketConn
	listeners  [2]net.Listener
	mu         sync.Mutex
	closed     bool
	timer      *time.Timer
	expires    time.Time
	cancel     context.CancelFunc
	generation int64
	policy     *outboundAccess
	concurrent chan struct{}
}

func (g *nativeGateway) namespace() string {
	return fmt.Sprintf("/proc/%d/fd/%d", os.Getpid(), g.ns.Fd())
}
func (g *nativeGateway) invalidate() {
	if g.timer != nil {
		g.timer.Stop()
		g.timer = nil
	}
	if g.cancel != nil {
		g.cancel()
		g.cancel = nil
	}
	g.policy = nil
}
func (g *nativeGateway) revoke() { g.mu.Lock(); defer g.mu.Unlock(); g.invalidate() }
func (g *nativeGateway) close() {
	g.mu.Lock()
	if g.closed {
		g.mu.Unlock()
		return
	}
	g.closed = true
	g.invalidate()
	g.mu.Unlock()
	for _, l := range g.listeners {
		if l != nil {
			l.Close()
		}
	}
	if g.check != nil {
		g.check.Close()
	}
	if g.tun != nil {
		g.tun.Close()
	}
	if g.ns != nil {
		g.ns.Close()
	}
}

// Never unlock a thread with another network namespace. Linux closes this
// unnamed namespace when the last VMM and broker descriptors disappear.
func openGateway(ctx context.Context, uid int) (*nativeGateway, error) {
	g := &nativeGateway{concurrent: make(chan struct{}, 64)}
	done := make(chan error, 1)
	go func() {
		goruntime.LockOSThread()
		if err := unix.Unshare(unix.CLONE_NEWNET); err != nil {
			done <- err
			return
		}
		done <- g.setup(ctx, uid)
	}()
	if err := <-done; err != nil {
		g.close()
		return nil, err
	}
	for i, l := range g.listeners {
		go g.accept(l, i)
	}
	go g.datagrams()
	return g, nil
}

func (g *nativeGateway) setup(ctx context.Context, uid int) error {
	var err error
	g.ns, err = os.Open("/proc/thread-self/ns/net")
	if err != nil {
		return err
	}
	// No host route, veth, bridge or global forwarding. ri0 faces exactly one
	// Guest, and the only other path is a private, userspace-terminated TUN.
	fd, err := unix.Open("/dev/net/tun", unix.O_RDWR|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	req, err := unix.NewIfreq("ri-flow")
	if err != nil {
		unix.Close(fd)
		return err
	}
	req.SetUint16(unix.IFF_TUN | unix.IFF_NO_PI)
	if err = unix.IoctlIfreq(fd, unix.TUNSETIFF, req); err != nil {
		unix.Close(fd)
		return err
	}
	// Register with Go netpoll only once the device supports poll(2).
	g.tun = os.NewFile(uintptr(fd), "ri-flow")
	for _, args := range [][]string{
		{"tuntap", "add", "dev", tapDevice, "mode", "tap", "user", strconv.Itoa(uid)},
		{"addr", "add", gatewayIP + "/30", "dev", tapDevice},
		{"link", "set", tapDevice, "up"},
		{"link", "set", "ri-flow", "up"},
		{"route", "add", "default", "dev", "ri-flow"},
	} {
		if err := exec.CommandContext(ctx, "/usr/sbin/ip", args...).Run(); err != nil {
			return err
		}
	}
	if err = setupBrokerRule(); err != nil {
		return err
	}
	if err = os.WriteFile("/proc/sys/net/ipv4/ip_forward", []byte("1"), 0); err != nil {
		return err
	}
	g.check, err = net.ListenPacket("ip4:icmp", gatewayIP)
	if err != nil {
		return err
	}
	for i, p := range []int{streamPort, 18081} {
		g.listeners[i], err = net.Listen("tcp4", gatewayIP+":"+strconv.Itoa(p))
		if err != nil {
			return err
		}
	}
	return nil
}

func (g *nativeGateway) current() *outboundAccess {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || !time.Now().Before(g.expires) {
		return nil
	}
	return g.policy
}
func (g *nativeGateway) expire() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if !time.Now().Before(g.expires) {
		g.invalidate()
	}
}

// The first lease requires a positive link check, even on imported kernels.
// Renewals do not touch Guest Agent execution or a running command.
func (g *nativeGateway) apply(ctx context.Context, c GuestConfig) error {
	if c.Project.Mode == "disabled" || c.User.Mode == "disabled" {
		g.revoke()
		return nil
	}
	if c.LeaseUntil.After(time.Now().Add(90*time.Second)) || !c.LeaseUntil.After(time.Now()) {
		g.revoke()
		return staleSettings()
	}
	policy, err := freshAccess(c)
	if err != nil {
		g.revoke()
		return networkUnavailable()
	}
	if g.current() == nil {
		if err = g.probe(ctx); err != nil {
			return networkUnavailable()
		}
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closed || !time.Now().Before(c.LeaseUntil) {
		return networkUnavailable()
	}
	if g.policy == nil || g.generation != c.Generation || !time.Now().Before(g.expires) {
		g.invalidate()
		policy.ctx, g.cancel = context.WithCancel(context.Background())
		g.policy = policy
		g.generation = c.Generation
	} else if c.LeaseUntil.Before(g.expires) {
		return staleSettings()
	}
	g.expires = c.LeaseUntil
	if g.timer != nil {
		g.timer.Stop()
	}
	g.timer = time.AfterFunc(time.Until(c.LeaseUntil), g.expire)
	return nil
}
