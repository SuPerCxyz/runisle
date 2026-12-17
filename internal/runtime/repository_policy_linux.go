package runtime

import (
	"context"
	"net/netip"
	"time"
)

// RepositoryEndpoint resolves an exact authorized SSH host inside the same
// egress namespace as the Native gateway. The caller connects to this numeric
// address only. Never pass a second, independently resolved URL to SSH.
func RepositoryEndpoint(ctx context.Context, c GuestConfig, host string, port int) (netip.Addr, error) {
	deny := func() (netip.Addr, error) { return netip.Addr{}, badGuestConfig() }
	if !c.NetworkEnabled || !time.Now().Before(c.LeaseUntil) || port < 1 || port > 65535 {
		return deny()
	}
	a, e := freshAccess(c)
	if e != nil {
		return deny()
	}
	if addr, e := netip.ParseAddr(host); e == nil {
		if !a.match(ctx, addr, "", "tcp", port) {
			return deny()
		}
		return addr, nil
	}
	if !approvedName(host) || !a.permitsName(host, port) {
		return deny()
	}
	answers, e := resolveDomain(ctx, host)
	if e != nil || len(answers) == 0 || len(answers) > 16 {
		return deny()
	}
	for _, ip := range answers {
		if !a.match(ctx, ip, host, "tcp", port) {
			return deny()
		}
	}
	return answers[0], nil
}
