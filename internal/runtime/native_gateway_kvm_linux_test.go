package runtime

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"net"
	"net/netip"
	"os"
	"runisle/internal/guestarchive"
	"testing"
	"time"
)

// Opt-in only, on a disposable Rocky test node installed from the signed-off
// offline bundle. Never open the service's state directory or public network.
func TestGatewayIsolatedKVM(t *testing.T) {
	if os.Getenv("RUNISLE_EGRESS_ACCEPTANCE") != "isolated-rocky" {
		t.Skip("requires the dedicated isolated KVM lab")
	}
	var c struct{ Host NativeConfig }
	body, err := os.ReadFile("/etc/runisle/native-host.json")
	if err != nil || json.Unmarshal(body, &c) != nil {
		t.Fatal("missing test host configuration")
	}
	c.Host.Root, err = os.MkdirTemp("/root", "rg-")
	if err != nil {
		t.Fatal(err)
	}
	c.Host.FirstUID += 8
	c.Host.FirstGID += 8
	c.Host.MaxVMs = 1
	c.Host.ImageFactory = nil
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	t.Setenv("RUNISLE_NATIVE_EGRESS", "1")
	t.Setenv("RUNISLE_BUSINESS_CIDRS", "10.223.70.0/30")
	h, err := NewNative(ctx, c.Host)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := h.Close(ctx); err != nil {
			t.Error(err)
		}
	}()
	lease := GuestConfig{TenantID: "test", ProjectID: "prj_test", SandboxID: "sandbox_test", Generation: 1, NetworkEnabled: true}
	probe, err := openGateway(ctx, c.Host.FirstUID)
	if err != nil {
		t.Fatal("namespace", err)
	}
	probe.close()
	t.Log("private TAP and broker prepared")
	req := CreateRequest{BuildRef: h.BuildRef(), CreationKey: imageKey(), Timeout: time.Minute, CPUCount: 1, MemoryMB: 384, Config: &lease}
	inst, err := h.Create(ctx, req)
	if err != nil {
		t.Fatal("create", err)
	}
	ref := Ref{ID: inst.ID, CreationKey: req.CreationKey}
	ready, err := h.Probe(ctx, ref, c.Host.MarkerSHA256)
	if err != nil || !ready.BuildVerified {
		t.Fatal("guest agent", err)
	}
	t.Log("verified existing guest and build")
	lease.Project = OutboundPolicy{Mode: "allowlist", Allow: []OutboundRule{{Protocol: "tcp", Target: "10.223.70.2", Port: 18088}}}
	lease.Project.Allow = append(lease.Project.Allow, OutboundRule{Protocol: "icmp", Target: "10.223.70.2"}, OutboundRule{Protocol: "tcp", Target: "allowed.lab.test", Port: 18088})
	lease.User = lease.Project
	lease.LeaseUntil = time.Now().Add(45 * time.Second)
	text := "[global]\nindex-url=http://pypi.easystack.cn/pypi/simple\nextra-index-url=https://mirrors.nju.edu.cn/pypi/web/simple\ntrusted-host=pypi.easystack.cn\n"
	lease.HomeFiles = []HomeFile{{Path: ".pip/pip.conf", Content: text, SHA256: guestarchive.FileDigest([]byte(text))}}
	if err := h.ApplyGuestConfig(ctx, ref, lease); err != nil {
		t.Fatal("apply", err)
	}
	f, err := h.ReadFile(ctx, ref, lease.HomeFiles[0].Path, 0, 2048)
	if err != nil || string(f.Content) != text {
		t.Fatal("managed file", err)
	}
	t.Log("verified address, link and HOME file")
	if err := h.ApplyGuestConfig(ctx, ref, lease); err != nil {
		t.Fatal("replay", err)
	}
	wrong := lease
	wrong.ProjectID = "prj_other"
	if h.ApplyGuestConfig(ctx, ref, wrong) == nil {
		t.Fatal("project mismatch accepted")
	}
	check := func(name, cmd string, want bool) {
		r, e := h.Exec(ctx, ref, Command{Tag: imageKey(), Executable: "/bin/busybox", Args: []string{"sh", "-c", cmd}, Directory: "/workspace", Timeout: 4 * time.Second})
		if e != nil || r.TimedOut || (r.Code == 0) != want {
			t.Errorf("%s: code=%d err=%v stdout=%.80s stderr=%.80s", name, r.Code, e, r.Stdout, r.Stderr)
		} else {
			t.Log(name, "ok")
		}
	}
	const fetch = "/bin/busybox wget -T 2 -qO- http://10.223.70.2:18088/ | /bin/busybox grep -qx runisle70"
	check("direct tcp", fetch, true)
	check("ICMP group", "/bin/busybox cat /proc/sys/net/ipv4/ping_group_range | /bin/busybox grep 1000", true)
	check("explicit http", "http_proxy=http://192.0.2.1:18081 /bin/busybox wget -T 2 -qO- http://allowed.lab.test:18088/ | /bin/busybox grep -qx runisle70", true)
	check("blocked port", "/bin/busybox wget -T 2 -qO- http://10.223.70.2:18090/ | /bin/busybox grep -qx runisle70", false)
	modified := HomeFile{Path: ".pip/pip.conf", Content: "[global]\nno-index = true\n", PreviousSHA256: f.SHA256}
	modified.SHA256 = guestarchive.FileDigest([]byte(modified.Content))
	if err := h.installHome(ctx, ref, []HomeFile{modified}); err != nil {
		t.Fatal("edit", err)
	}
	deletion := HomeFile{Path: modified.Path, PreviousSHA256: f.SHA256}
	if h.installHome(ctx, ref, []HomeFile{deletion}) == nil {
		t.Fatal("stale CAS accepted")
	}
	deletion.PreviousSHA256 = modified.SHA256
	if err := h.installHome(ctx, ref, []HomeFile{deletion}); err != nil {
		t.Fatal("remove", err)
	}
	t.Log("CAS edit, stale conflict and removal ok")
	lease.Generation++
	lease.HomeFiles = nil
	lease.Project = OutboundPolicy{Mode: "disabled"}
	if err := h.ApplyGuestConfig(ctx, ref, lease); err != nil {
		t.Fatal(err)
	}
	check("revocation", fetch, false)
	if err := h.Kill(ctx, ref); err != nil {
		t.Fatal(err)
	}
	t.Log("revoked and released")
}

// The peer is a local isolated echo responder on the test-only veth, never
// an Internet address. The Linux connected raw socket includes its IP header.
func TestGatewayIsolatedEcho(t *testing.T) {
	if os.Getenv("RUNISLE_EGRESS_ACCEPTANCE") != "isolated-echo" {
		t.Skip("requires the dedicated peer network namespace")
	}
	target := netip.MustParseAddr("10.223.70.2")
	c, e := net.DialTimeout("ip4:icmp", target.String(), time.Second)
	if e != nil {
		t.Fatal(e)
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(time.Second))
	packet := append([]byte{8, 0, 0, 0, 0x51, 0x2a, 0, 1}, []byte("RunIsle70")...)
	binary.BigEndian.PutUint16(packet[2:], checksum(packet))
	if _, e = c.Write(packet); e != nil {
		t.Fatal(e)
	}
	var raw [1500]byte
	n, e := c.Read(raw[:])
	if e != nil {
		t.Fatal(e)
	}
	t.Log("raw read", n, "IP header", int(raw[0]&15)*4, "ICMP bytes", len(packet))
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if !echo(ctx, target, packet) {
		t.Fatal("isolated ICMP echo reply not confirmed")
	}
}
