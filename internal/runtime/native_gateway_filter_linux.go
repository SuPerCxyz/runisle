package runtime

import (
	"encoding/binary"
	"errors"
	"net/netip"
	"syscall"
	"unsafe"

	"golang.org/x/sys/unix"
)

// This atomic nf_tables transaction installs one fixed rule in a *new*
// network namespace. There is no shell, persistent table or host firewall
// update. TCP to the gateway itself keeps its original service port.
// Other TCP sessions terminate in a broker, not a routed interface.
const streamPort = 18082

func nla(t uint16, value []byte) []byte {
	b := make([]byte, (len(value)+7)&^3)
	binary.NativeEndian.PutUint16(b, uint16(4+len(value)))
	binary.NativeEndian.PutUint16(b[2:], t)
	copy(b[4:], value)
	return b
}
func nlas(parts ...[]byte) []byte {
	var out []byte
	for _, a := range parts {
		out = append(out, a...)
	}
	return out
}
func nlGroup(t uint16, parts ...[]byte) []byte { return nla(t|unix.NLA_F_NESTED, nlas(parts...)) }
func nlName(t uint16, s string) []byte         { return nla(t, append([]byte(s), 0)) }
func nlNumber(t uint16, n uint32) []byte       { return nla(t, binary.BigEndian.AppendUint32(nil, n)) }
func nfExpr(name string, attrs ...[]byte) []byte {
	return nlGroup(unix.NFTA_LIST_ELEM, nlName(unix.NFTA_EXPR_NAME, name), nlGroup(unix.NFTA_EXPR_DATA, attrs...))
}
func nfCompare(op uint32, value []byte) []byte {
	return nfExpr("cmp", nlNumber(unix.NFTA_CMP_SREG, unix.NFT_REG_1), nlNumber(unix.NFTA_CMP_OP, op), nlGroup(unix.NFTA_CMP_DATA, nla(unix.NFTA_DATA_VALUE, value)))
}
func tcpBatch() []byte {
	batch := func(seq uint32, t uint16, attrs ...[]byte) []byte {
		buf := make([]byte, 20)
		flags := uint16(unix.NLM_F_REQUEST)
		if len(attrs) == 0 {
			binary.BigEndian.PutUint16(buf[18:], unix.NFNL_SUBSYS_NFTABLES)
		} else {
			buf[16] = unix.AF_INET
			flags |= unix.NLM_F_CREATE | unix.NLM_F_ACK
			t |= unix.NFNL_SUBSYS_NFTABLES << 8
			buf = append(buf, nlas(attrs...)...)
		}
		binary.NativeEndian.PutUint32(buf, uint32(len(buf)))
		binary.NativeEndian.PutUint16(buf[4:], t)
		binary.NativeEndian.PutUint16(buf[6:], flags)
		binary.NativeEndian.PutUint32(buf[8:], seq)
		return buf
	}
	priority := int32(-100)
	gateway := netip.MustParseAddr(gatewayIP).As4()
	return nlas(batch(1, unix.NFNL_MSG_BATCH_BEGIN),
		batch(2, unix.NFT_MSG_NEWTABLE, nlName(unix.NFTA_TABLE_NAME, "runisle")),
		batch(3, unix.NFT_MSG_NEWCHAIN, nlName(unix.NFTA_CHAIN_TABLE, "runisle"), nlName(unix.NFTA_CHAIN_NAME, "ingress"), nlName(unix.NFTA_CHAIN_TYPE, "nat"), nlGroup(unix.NFTA_CHAIN_HOOK, nlNumber(unix.NFTA_HOOK_HOOKNUM, 0), nlNumber(unix.NFTA_HOOK_PRIORITY, uint32(priority)))),
		batch(4, unix.NFT_MSG_NEWRULE, nlName(unix.NFTA_RULE_TABLE, "runisle"), nlName(unix.NFTA_RULE_CHAIN, "ingress"), nlGroup(unix.NFTA_RULE_EXPRESSIONS,
			nfExpr("meta", nlNumber(unix.NFTA_META_KEY, unix.NFT_META_L4PROTO), nlNumber(unix.NFTA_META_DREG, unix.NFT_REG_1)), nfCompare(unix.NFT_CMP_EQ, []byte{unix.IPPROTO_TCP}),
			nfExpr("payload", nlNumber(unix.NFTA_PAYLOAD_DREG, unix.NFT_REG_1), nlNumber(unix.NFTA_PAYLOAD_BASE, unix.NFT_PAYLOAD_NETWORK_HEADER), nlNumber(unix.NFTA_PAYLOAD_OFFSET, 16), nlNumber(unix.NFTA_PAYLOAD_LEN, 4)),
			nfCompare(unix.NFT_CMP_NEQ, gateway[:]),
			nfExpr("immediate", nlNumber(unix.NFTA_IMMEDIATE_DREG, unix.NFT_REG_1), nlGroup(unix.NFTA_IMMEDIATE_DATA, nla(unix.NFTA_DATA_VALUE, binary.BigEndian.AppendUint16(nil, streamPort)))),
			nfExpr("redir", nlNumber(unix.NFTA_REDIR_REG_PROTO_MIN, unix.NFT_REG_1)))),
		batch(5, unix.NFNL_MSG_BATCH_END))
}
func setupBrokerRule() error {
	fd, err := unix.Socket(unix.AF_NETLINK, unix.SOCK_RAW|unix.SOCK_CLOEXEC, unix.NETLINK_NETFILTER)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.SetsockoptTimeval(fd, unix.SOL_SOCKET, unix.SO_RCVTIMEO, &unix.Timeval{Sec: 3}); err != nil {
		return err
	}
	if err := unix.Sendto(fd, tcpBatch(), 0, &unix.SockaddrNetlink{Family: unix.AF_NETLINK}); err != nil {
		return err
	}
	var buf [8192]byte
	ack := map[uint32]bool{}
	for len(ack) < 3 {
		n, addr, err := unix.Recvfrom(fd, buf[:], 0)
		if err != nil {
			return err
		}
		sender, ok := addr.(*unix.SockaddrNetlink)
		if !ok || sender.Pid != 0 {
			return errors.New("invalid network filter origin")
		}
		msgs, err := syscall.ParseNetlinkMessage(buf[:n])
		if err != nil {
			return err
		}
		for _, msg := range msgs {
			if msg.Header.Type != unix.NLMSG_ERROR || len(msg.Data) < 4 {
				return errors.New("invalid network filter response")
			}
			if v := int32(binary.NativeEndian.Uint32(msg.Data)); v != 0 {
				return unix.Errno(-v)
			}
			if seq := msg.Header.Seq; seq >= 2 && seq <= 4 {
				ack[seq] = true
			}
		}
	}
	return nil
}
func socketDestination(c syscall.Conn) (dst netip.AddrPort) {
	raw, err := c.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		var addr unix.RawSockaddrInet4
		size := uint32(unsafe.Sizeof(addr))
		_, _, e := unix.Syscall6(unix.SYS_GETSOCKOPT, fd, unix.SOL_IP, unix.SO_ORIGINAL_DST, uintptr(unsafe.Pointer(&addr)), uintptr(unsafe.Pointer(&size)), 0)
		if e == 0 && size == uint32(unsafe.Sizeof(addr)) && addr.Family == unix.AF_INET {
			dst = netip.AddrPortFrom(netip.AddrFrom4(addr.Addr), binary.BigEndian.Uint16(binary.NativeEndian.AppendUint16(nil, addr.Port)))
		}
	})
	return
}
