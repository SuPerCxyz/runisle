package runtime

import (
	"context"
	"net/netip"
	"testing"
	"time"
)

func TestGatewayBoundaries(t *testing.T) {
	t.Setenv("RUNISLE_UPLINK", "1")
	t.Setenv("RUNISLE_BUSINESS_CIDRS", "10.0.0.0/8")
	t.Setenv("RUNISLE_RESERVED_CIDRS", "10.80.0.0/16")
	project := OutboundPolicy{Mode: "business", Deny: []OutboundRule{{Protocol: "tcp", Target: "10.12.34.0/24", Port: 443}}}
	user := OutboundPolicy{Mode: "business"}
	a, e := freshAccess(GuestConfig{Project: project, User: user})
	if e != nil {
		t.Fatal(e)
	}
	a.self = []netip.Addr{netip.MustParseAddr("10.70.0.1")}
	ctx := context.Background()
	for _, tt := range []struct {
		ip   string
		port int
		ok   bool
	}{
		{"127.0.0.1", 443, false}, {"169.254.169.254", 80, false}, {"10.223.71.2", 80, false},
		{"10.0.2.3", 53, false}, {"192.0.2.1", 18081, false}, {"10.80.0.12", 443, false},
		{"10.12.34.1", 443, false}, {"10.12.34.1", 80, true}, {"10.70.0.1", 80, false},
		{"172.16.2.2", 80, false}, {"192.168.0.1", 80, false}, {"8.8.8.8", 443, true},
	} {
		if a.match(ctx, netip.MustParseAddr(tt.ip), "", "tcp", tt.port) != tt.ok {
			t.Errorf("unexpected boundary for %v", tt)
		}
	}
	a.policies[1] = OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{{Protocol: "tcp", Target: "service.lab.test", Port: 443}}}
	ip := netip.MustParseAddr("10.1.2.3")
	if a.match(ctx, ip, "", "tcp", 443) || !a.match(ctx, ip, "service.lab.test", "tcp", 443) || a.match(ctx, ip, "service.lab.test", "udp", 443) {
		t.Fatal("explicit name boundary")
	}
	a.policies[0].Mode = "disabled"
	if a.match(ctx, ip, "service.lab.test", "tcp", 443) {
		t.Fatal("disabled did not override user")
	}
}

func TestGatewayWildcardPolicy(t *testing.T) {
	t.Setenv("RUNISLE_UPLINK", "")
	t.Setenv("RUNISLE_BUSINESS_CIDRS", "")
	t.Setenv("RUNISLE_RESERVED_CIDRS", "")
	ctx := context.Background()
	allowZero := OutboundRule{Protocol: "tcp", Target: "0.0.0.0/0", Port: 443}
	if p := ruleRange("0.0.0.0/0"); !p.IsValid() || p.Bits() != 0 || p.Addr().String() != "0.0.0.0" {
		t.Fatalf("canonical IPv4 /0 rejected: %v", p)
	}
	for _, target := range []string{"::/0", "::ffff:0.0.0.0/96", "0.0.0.0/00", "1.2.3.4/0"} {
		if ruleRange(target).IsValid() {
			t.Fatalf("non-canonical or non-IPv4 /0 accepted: %s", target)
		}
	}
	a, err := freshAccess(GuestConfig{
		Project: OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{allowZero}},
		User:    OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{allowZero}},
	})
	if err != nil {
		t.Fatal(err)
	}
	a.self = []netip.Addr{netip.MustParseAddr("9.9.9.9")}
	for _, tt := range []struct {
		ip   string
		port int
		ok   bool
	}{
		{"8.8.8.8", 443, true}, {"1.1.1.1", 443, true},
		{"8.8.8.8", 80, false}, {"1.1.1.1", 444, false},
		{"127.0.0.1", 443, false}, {"169.254.169.254", 443, false},
		{"10.223.71.2", 443, false}, {"10.0.2.3", 443, false},
		{"10.0.0.1", 443, false}, {"172.16.0.1", 443, false}, {"192.168.1.1", 443, false},
		{"100.64.0.1", 443, false}, {"192.0.2.1", 443, false},
		{"198.18.0.1", 443, false}, {"198.51.100.1", 443, false}, {"203.0.113.1", 443, false},
		{"224.0.0.1", 443, false}, {"0.0.0.0", 443, false}, {"255.255.255.255", 443, false},
		{"9.9.9.9", 443, false}, {"2001:4860:4860::8888", 443, false},
	} {
		if a.match(ctx, netip.MustParseAddr(tt.ip), "", "tcp", tt.port) != tt.ok {
			t.Errorf("wildcard boundary mismatch for %v", tt)
		}
	}
	if !a.permitsName("api.example.test", 443) || a.permitsName("api.example.test", 80) {
		t.Fatal("explicit proxy wildcard permission mismatch")
	}
	if !a.match(ctx, netip.MustParseAddr("93.184.216.34"), "api.example.test", "tcp", 443) {
		t.Fatal("resolved public IPv4 denied under /0")
	}
	if a.match(ctx, netip.MustParseAddr("10.1.2.3"), "api.example.test", "tcp", 443) {
		t.Fatal("resolved private IPv4 allowed under /0")
	}

	t.Setenv("RUNISLE_RESERVED_CIDRS", "93.184.216.0/24")
	reserved, err := freshAccess(GuestConfig{
		Project: OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{allowZero}},
		User:    OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{allowZero}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if reserved.match(ctx, netip.MustParseAddr("93.184.216.34"), "", "tcp", 443) ||
		!reserved.match(ctx, netip.MustParseAddr("8.8.8.8"), "", "tcp", 443) {
		t.Fatal("site reserved address bypassed /0")
	}
	t.Setenv("RUNISLE_RESERVED_CIDRS", "")

	allowTwo := []OutboundRule{allowZero, {Protocol: "tcp", Target: "0.0.0.0/0", Port: 80}}
	denyZero := OutboundPolicy{Mode: "allowlist", Allow: allowTwo, Deny: []OutboundRule{allowZero}}
	denied, err := freshAccess(GuestConfig{Project: denyZero, User: OutboundPolicy{Mode: "allowlist", Allow: allowTwo}})
	if err != nil {
		t.Fatal(err)
	}
	if denied.match(ctx, netip.MustParseAddr("8.8.8.8"), "", "tcp", 443) || !denied.match(ctx, netip.MustParseAddr("8.8.8.8"), "", "tcp", 80) ||
		denied.permitsName("api.example.test", 443) || !denied.permitsName("api.example.test", 80) {
		t.Fatal("deny /0 did not win for matching protocol and port")
	}
	partial := OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{allowZero}, Deny: []OutboundRule{{Protocol: "tcp", Target: "1.1.1.1/32", Port: 443}}}
	denied, err = freshAccess(GuestConfig{Project: partial, User: OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{allowZero}}})
	if err != nil {
		t.Fatal(err)
	}
	if denied.match(ctx, netip.MustParseAddr("1.1.1.1"), "", "tcp", 443) || !denied.match(ctx, netip.MustParseAddr("8.8.8.8"), "", "tcp", 443) {
		t.Fatal("specific deny over /0 failed")
	}
	named := OutboundPolicy{
		Mode:  "allowlist",
		Allow: []OutboundRule{allowZero},
		Deny:  []OutboundRule{{Protocol: "tcp", Target: "blocked.example.test", Port: 443}},
	}
	denied, err = freshAccess(GuestConfig{Project: named, User: OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{allowZero}}})
	if err != nil {
		t.Fatal(err)
	}
	if denied.permitsName("blocked.example.test", 443) || !denied.permitsName("allowed.example.test", 443) ||
		denied.match(ctx, netip.MustParseAddr("8.8.8.8"), "blocked.example.test", "tcp", 443) {
		t.Fatal("exact domain deny did not take precedence over /0")
	}

	udpAllow := OutboundRule{Protocol: "udp", Target: "0.0.0.0/0", Port: 53}
	udpAccess, err := freshAccess(GuestConfig{
		Project: OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{udpAllow}},
		User:    OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{udpAllow}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !udpAccess.match(ctx, netip.MustParseAddr("8.8.8.8"), "", "udp", 53) ||
		udpAccess.match(ctx, netip.MustParseAddr("8.8.8.8"), "", "udp", 54) ||
		udpAccess.match(ctx, netip.MustParseAddr("8.8.8.8"), "", "tcp", 53) ||
		udpAccess.match(ctx, netip.MustParseAddr("127.0.0.1"), "", "udp", 53) ||
		udpAccess.match(ctx, netip.MustParseAddr("169.254.169.254"), "", "udp", 53) {
		t.Fatal("UDP /0 boundary mismatch")
	}
	udpDeny := OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{udpAllow}, Deny: []OutboundRule{udpAllow}}
	udpAccess, err = freshAccess(GuestConfig{Project: udpDeny, User: OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{udpAllow}}})
	if err != nil {
		t.Fatal(err)
	}
	if udpAccess.match(ctx, netip.MustParseAddr("8.8.8.8"), "", "udp", 53) {
		t.Fatal("UDP deny /0 did not win")
	}

	icmpAllow := OutboundRule{Protocol: "icmp", Target: "0.0.0.0/0"}
	icmpAccess, err := freshAccess(GuestConfig{
		Project: OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{icmpAllow}},
		User:    OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{icmpAllow}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !icmpAccess.match(ctx, netip.MustParseAddr("8.8.8.8"), "", "icmp", 0) ||
		icmpAccess.match(ctx, netip.MustParseAddr("8.8.8.8"), "", "tcp", 0) ||
		icmpAccess.match(ctx, netip.MustParseAddr("10.0.0.1"), "", "icmp", 0) ||
		icmpAccess.match(ctx, netip.MustParseAddr("192.0.2.1"), "", "icmp", 0) {
		t.Fatal("ICMP /0 boundary mismatch")
	}
	icmpDeny := OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{icmpAllow}, Deny: []OutboundRule{icmpAllow}}
	icmpAccess, err = freshAccess(GuestConfig{Project: icmpDeny, User: OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{icmpAllow}}})
	if err != nil {
		t.Fatal(err)
	}
	if icmpAccess.match(ctx, netip.MustParseAddr("8.8.8.8"), "", "icmp", 0) {
		t.Fatal("ICMP deny /0 did not win")
	}

	for _, bad := range []OutboundRule{{Protocol: "tcp", Target: "::/0", Port: 443}, {Protocol: "tcp", Target: "::ffff:0.0.0.0/96", Port: 443}} {
		if _, err := freshAccess(GuestConfig{
			Project: OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{bad}},
			User:    OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{{Protocol: "tcp", Target: "8.8.8.8/32", Port: 443}}},
		}); err == nil {
			t.Fatalf("freshAccess accepted unsupported wildcard target %q", bad.Target)
		}
	}
}

func TestGatewayRevocation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	g := &nativeGateway{policy: &outboundAccess{ctx: ctx}, cancel: cancel, expires: time.Now().Add(time.Minute)}
	if g.current() == nil {
		t.Fatal("missing initial lease")
	}
	g.revoke()
	if g.current() != nil || ctx.Err() == nil {
		t.Fatal("revocation must cancel existing flows")
	}
	g.close()
	g.close()
}
