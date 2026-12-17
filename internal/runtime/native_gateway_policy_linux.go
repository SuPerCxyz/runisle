package runtime

import (
	"context"
	"net"
	"net/netip"
	"os"
	"regexp"
	"strings"
	"time"
)

type outboundAccess struct {
	ctx      context.Context
	policies [2]OutboundPolicy
	business []netip.Prefix
	reserved []netip.Prefix
	self     []netip.Addr
}

var outboundHost = regexp.MustCompile(`^[a-z0-9][a-z0-9.-]*[a-z0-9]$`)

func approvedName(s string) bool {
	if len(s) > 253 || !outboundHost.MatchString(s) || !strings.Contains(s, ".") {
		return false
	}
	for _, label := range strings.Split(s, ".") {
		if len(label) == 0 || len(label) > 63 || strings.HasPrefix(label, "-") || strings.HasSuffix(label, "-") {
			return false
		}
	}
	return strings.ContainsAny(s[strings.LastIndexByte(s, '.')+1:], "abcdefghijklmnopqrstuvwxyz")
}
func prefixes(list string) ([]netip.Prefix, error) {
	var out []netip.Prefix
	if list == "" {
		return nil, nil
	}
	for _, v := range strings.Split(list, ",") {
		p, err := netip.ParsePrefix(strings.TrimSpace(v))
		if err != nil || !p.Addr().Is4() || p != p.Masked() {
			return nil, badGuestConfig()
		}
		out = append(out, p)
	}
	return out, nil
}
func inRanges(ip netip.Addr, ranges []netip.Prefix) bool {
	for _, p := range ranges {
		if p.Contains(ip) {
			return true
		}
	}
	return false
}
func freshAccess(c GuestConfig) (*outboundAccess, error) {
	a := &outboundAccess{policies: [2]OutboundPolicy{c.Project, c.User}}
	var err error
	a.business, err = prefixes(os.Getenv("RUNISLE_BUSINESS_CIDRS"))
	if err != nil {
		return nil, err
	}
	a.reserved, err = prefixes(os.Getenv("RUNISLE_RESERVED_CIDRS"))
	if err != nil {
		return nil, err
	}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	for _, addr := range addrs {
		if p, err := netip.ParsePrefix(addr.String()); err == nil {
			a.self = append(a.self, p.Addr().Unmap())
		}
	}
	for _, p := range a.policies {
		if p.Mode != "allowlist" && p.Mode != "business" && p.Mode != "disabled" || len(p.Allow) > 32 || len(p.Deny) > 32 {
			return nil, badGuestConfig()
		}
		for _, rules := range [][]OutboundRule{p.Allow, p.Deny} {
			for _, r := range rules {
				if r.Protocol == "icmp" && r.Port != 0 || r.Protocol != "icmp" && (r.Protocol != "tcp" && r.Protocol != "udp" || r.Port < 1 || r.Port > 65535) {
					return nil, badGuestConfig()
				}
				if !ruleRange(r.Target).IsValid() && (r.Protocol != "tcp" || !approvedName(r.Target)) {
					return nil, badGuestConfig()
				}
			}
		}
	}
	return a, nil
}
func ruleRange(target string) netip.Prefix {
	if ip, err := netip.ParseAddr(target); err == nil && ip.Is4() {
		return netip.PrefixFrom(ip, 32)
	}
	if p, err := netip.ParsePrefix(target); err == nil && p.Addr().Is4() && p == p.Masked() && (p.Bits() > 0 || p.Addr().IsUnspecified()) {
		return p
	}
	return netip.Prefix{}
}

// In the isolated single-node uplink namespace, only the QEMU DNS stub
// is reachable for resolution. Use absolute names, never a host search suffix.
func resolveDomain(ctx context.Context, name string) ([]netip.Addr, error) {
	resolver := net.DefaultResolver
	if os.Getenv("RUNISLE_UPLINK") == "1" {
		resolver = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, "10.223.71.3:53")
		}}
	}
	answers, err := resolver.LookupNetIP(ctx, "ip4", name+".")
	for i := range answers {
		answers[i] = answers[i].Unmap()
	}
	return answers, err
}

var systemRanges, _ = prefixes("0.0.0.0/8,100.64.0.0/10,127.0.0.0/8,169.254.0.0/16,192.0.0.0/24,192.0.2.0/24,198.18.0.0/15,198.51.100.0/24,203.0.113.0/24,224.0.0.0/3")

var uplinkReserved, _ = prefixes("10.0.2.0/24,10.223.71.0/24")

func (a *outboundAccess) safe(ip netip.Addr) bool {
	if os.Getenv("RUNISLE_UPLINK") == "1" && inRanges(ip, uplinkReserved) {
		return false
	}
	if !ip.Is4() || !ip.IsGlobalUnicast() || inRanges(ip, systemRanges) || inRanges(ip, a.reserved) {
		return false
	}
	for _, v := range a.self {
		if ip == v {
			return false
		}
	}
	return !ip.IsPrivate() || inRanges(ip, a.business)
}
func (a *outboundAccess) match(ctx context.Context, ip netip.Addr, name, proto string, port int) bool {
	if !a.safe(ip) || ctx.Err() != nil {
		return false
	}
	for _, p := range a.policies {
		if p.Mode == "disabled" {
			return false
		}
		for _, r := range p.Deny {
			if r.Protocol != proto || r.Port != port {
				continue
			}
			if prefix := ruleRange(r.Target); prefix.IsValid() {
				if prefix.Contains(ip) {
					return false
				}
			} else {
				if name == r.Target {
					return false
				}
				ips, e := resolveDomain(ctx, r.Target)
				if e != nil || len(ips) == 0 {
					return false
				}
				for _, v := range ips {
					if v.Unmap() == ip {
						return false
					}
				}
			}
		}
		// safe already restricted private destinations to the node ceiling.
		ok := p.Mode == "business"
		for _, r := range p.Allow {
			if r.Protocol == proto && r.Port == port && (ruleRange(r.Target).Contains(ip) || name != "" && name == r.Target) {
				ok = true
			}
		}
		if !ok {
			return false
		}
	}
	return ctx.Err() == nil
}
func (a *outboundAccess) permitsName(name string, port int) bool {
	for _, p := range a.policies {
		if p.Mode == "disabled" {
			return false
		}
		for _, r := range p.Deny {
			if r.Protocol != "tcp" || r.Port != port {
				continue
			}
			if r.Target == name {
				return false
			}
			if prefix := ruleRange(r.Target); prefix.IsValid() && prefix.Bits() == 0 {
				return false
			}
		}
		if p.Mode == "business" {
			continue
		}
		explicit := false
		for _, r := range p.Allow {
			if r.Protocol != "tcp" || r.Port != port {
				continue
			}
			if r.Target == name {
				explicit = true
			}
			if prefix := ruleRange(r.Target); prefix.IsValid() && prefix.Bits() == 0 {
				explicit = true
			}
		}
		if !explicit {
			return false
		}
	}
	return true
}
func (a *outboundAccess) dialTCP(ctx context.Context, name string, port int) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ip, err := netip.ParseAddr(name)
	ips := []netip.Addr{ip}
	if err != nil {
		if !approvedName(name) || !a.permitsName(name, port) {
			return nil, networkUnavailable()
		}
		ips, err = resolveDomain(ctx, name)
		if err != nil {
			return nil, err
		}
	} else {
		name = ""
	}
	for _, ip := range ips {
		if a.match(ctx, ip, name, "tcp", port) {
			return (&net.Dialer{}).DialContext(ctx, "tcp4", netip.AddrPortFrom(ip, uint16(port)).String())
		}
	}
	return nil, networkUnavailable()
}
