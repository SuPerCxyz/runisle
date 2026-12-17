package runtime

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"time"
)

func checksum(b []byte) uint16 {
	var sum uint32
	for len(b) > 1 {
		sum += uint32(binary.BigEndian.Uint16(b))
		b = b[2:]
	}
	if len(b) == 1 {
		sum += uint32(b[0]) << 8
	}
	for sum > 65535 {
		sum = (sum >> 16) + (sum & 65535)
	}
	return ^uint16(sum)
}
func (g *nativeGateway) probe(ctx context.Context) error {
	packet := make([]byte, 24)
	packet[0] = 8
	if _, err := rand.Read(packet[4:]); err != nil {
		return err
	}
	binary.BigEndian.PutUint16(packet[2:], checksum(packet))
	addr := &net.IPAddr{IP: net.ParseIP(guestIP)}
	for i := 0; i < 3 && ctx.Err() == nil; i++ {
		if err := g.check.SetDeadline(time.Now().Add(600 * time.Millisecond)); err != nil {
			return err
		}
		if _, err := g.check.WriteTo(packet, addr); err != nil {
			return err
		}
		var b [128]byte
		n, from, err := g.check.ReadFrom(b[:])
		if err == nil && from.String() == guestIP && n == len(packet) && b[0] == 0 && bytes.Equal(b[4:n], packet[4:]) {
			return nil
		}
	}
	return networkUnavailable()
}
func (g *nativeGateway) accept(l net.Listener, kind int) {
	for {
		c, e := l.Accept()
		if e != nil {
			g.close()
			return
		}
		a := g.current()
		if a == nil || c.RemoteAddr().(*net.TCPAddr).IP.String() != guestIP {
			c.Close()
			continue
		}
		select {
		case g.concurrent <- struct{}{}:
			go func() {
				defer func() { <-g.concurrent }()
				defer c.Close()
				done := context.AfterFunc(a.ctx, func() { c.Close() })
				defer done()
				c.SetDeadline(time.Now().Add(2 * time.Minute))
				if kind != 0 {
					a.web(c)
					return
				}
				dst := socketDestination(c.(*net.TCPConn))
				if !dst.IsValid() || dst.Port() == 0 {
					return
				}
				upstream, err := a.dialTCP(a.ctx, dst.Addr().String(), int(dst.Port()))
				if err != nil {
					return
				}
				defer upstream.Close()
				pipe(a.ctx, c, c, upstream)
			}()
		default:
			c.Close()
		}
	}
}
func pipe(ctx context.Context, client net.Conn, reader io.Reader, upstream net.Conn) {
	stop := context.AfterFunc(ctx, func() { client.Close(); upstream.Close() })
	defer stop()
	upstream.SetDeadline(time.Now().Add(2 * time.Minute))
	finished := make(chan struct{})
	go func() {
		_, _ = io.Copy(upstream, reader)
		if u, ok := upstream.(*net.TCPConn); ok {
			u.CloseWrite()
		}
		close(finished)
	}()
	_, _ = io.Copy(client, upstream)
	client.Close()
	upstream.Close()
	<-finished
}
func (g *nativeGateway) datagrams() {
	var b [2048]byte
	for {
		n, e := g.tun.Read(b[:])
		if e != nil {
			g.close()
			return
		}
		a := g.current()
		if a == nil || n < 28 || n > 1500 || b[0] != 0x45 || int(binary.BigEndian.Uint16(b[2:])) != n || binary.BigEndian.Uint16(b[6:])&0x3fff != 0 || !bytes.Equal(b[12:16], []byte{192, 0, 2, 2}) {
			continue
		}
		if b[9] != 17 && b[9] != 1 {
			continue
		}
		select {
		case g.concurrent <- struct{}{}:
			go func(packet []byte) { defer func() { <-g.concurrent }(); g.datagram(a, packet) }(bytes.Clone(b[:n]))
		default:
		}
	}
}

// Relay one bounded UDP request/response or ICMP echo. The connected
// upstream socket cannot return unsolicited traffic from other endpoints.
func (g *nativeGateway) datagram(a *outboundAccess, packet []byte) {
	ctx, cancel := context.WithTimeout(a.ctx, 4*time.Second)
	defer cancel()
	dst := netip.AddrFrom4([4]byte(packet[16:20]))
	buf := make([]byte, 1500)
	p := packet[20:]
	var n int
	if packet[9] == 17 {
		port := binary.BigEndian.Uint16(p[2:4])
		if port == 0 || binary.BigEndian.Uint16(p[:2]) == 0 || int(binary.BigEndian.Uint16(p[4:])) != len(p) || !a.match(ctx, dst, "", "udp", int(port)) {
			return
		}
		conn, err := (&net.Dialer{}).DialContext(ctx, "udp4", netip.AddrPortFrom(dst, port).String())
		if err != nil {
			return
		}
		defer conn.Close()
		stop := context.AfterFunc(ctx, func() { conn.Close() })
		defer stop()
		if _, err = conn.Write(p[8:]); err != nil {
			return
		}
		n, err = conn.Read(buf[28:])
		if err != nil {
			return
		}
		copy(buf[20:22], p[2:4])
		copy(buf[22:24], p[:2])
		binary.BigEndian.PutUint16(buf[24:], uint16(n+8))
		n += 28
	} else {
		if p[0] != 8 || p[1] != 0 || checksum(p) != 0 || !a.match(ctx, dst, "", "icmp", 0) {
			return
		}
		if !echo(ctx, dst, p) {
			return
		}
		copy(buf[20:], p)
		buf[20] = 0
		buf[22] = 0
		buf[23] = 0
		n = len(packet)
		binary.BigEndian.PutUint16(buf[22:], checksum(buf[20:n]))
	}
	buf[0] = 0x45
	buf[8] = 64
	buf[9] = packet[9]
	copy(buf[12:16], packet[16:20])
	copy(buf[16:20], packet[12:16])
	binary.BigEndian.PutUint16(buf[2:], uint16(n))
	binary.BigEndian.PutUint16(buf[10:], checksum(buf[:20]))
	if g.current() == a && ctx.Err() == nil {
		_, _ = g.tun.Write(buf[:n])
	}
}
func echo(ctx context.Context, dst netip.Addr, p []byte) bool {
	c, e := (&net.Dialer{}).DialContext(ctx, "ip4:icmp", dst.String())
	if e != nil {
		return false
	}
	defer c.Close()
	done := context.AfterFunc(ctx, func() { c.Close() })
	defer done()
	request := bytes.Clone(p)
	if _, e = rand.Read(request[4:8]); e != nil {
		return false
	}
	request[2] = 0
	request[3] = 0
	binary.BigEndian.PutUint16(request[2:], checksum(request))
	if _, e = c.Write(request); e != nil {
		return false
	}
	// ReadFromIP strips the IPv4 header on Linux. Conn.Read on a raw
	// IP socket would compare the 20+ byte IP header with the ICMP body.
	raw, ok := c.(*net.IPConn)
	if !ok {
		return false
	}
	var reply [1560]byte
	for i := 0; i < 8; i++ {
		n, from, err := raw.ReadFromIP(reply[:])
		if err != nil {
			return false
		}
		if n == len(p) && from != nil && from.IP.Equal(net.IP(dst.AsSlice())) && checksum(reply[:n]) == 0 && reply[0] == 0 && reply[1] == 0 && bytes.Equal(reply[4:n], request[4:]) {
			return true
		}
	}
	return false
}
