package platform

import (
	"context"
	"encoding/json"
	"errors"
	"runisle/internal/runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

func TestGuestHomePolicy(t *testing.T) {
	input := func(path, data string) HomeInput { return HomeInput{Path: path, Content: &data} }
	sample := "[global]\nindex-url=http://pypi.easystack.cn/pypi/simple\nextra-index-url=https://mirrors.nju.edu.cn/pypi/web/simple\ntrusted-host=pypi.easystack.cn\n"
	f := input(".pip/pip.conf", sample)
	got, err := homeFiles([]HomeInput{f, input(".config/runisle/sample.json", `{"sample":1}`)}, nil)
	if err != nil || len(got) != 2 || got[0].Content != sample || got[0].SHA256 != "3b985f388fe75bea4cf2454392101581b3eb7d96fcf601943bf5f0ac1981aa7e" {
		t.Fatal("pip configuration changed")
	}
	keep := HomeInput{Path: f.Path, SHA256: got[0].SHA256}
	if _, err := homeFiles([]HomeInput{keep}, got); err != nil {
		t.Fatal(err)
	}
	if _, err := homeFiles([]HomeInput{keep}, nil); err == nil {
		t.Fatal("retained unknown configuration")
	}
	for _, v := range [][]HomeInput{
		{input("../bad.conf", "")}, {input(".ssh/config.ini", "")}, {input("autostart.sh", "")}, {input("x.ini", "#!/bin/sh")}, {input("x.txt", "token=example")}, {input("x.toml", "https://name@example.test")}, {input("x.yml", "key: a\x00b")}, {input("x.json", "not-json")}, {input("x.txt", strings.Repeat("a", 16385))}, {f, f}, {f, input(".pip/pip.conf/y.cfg", "")}, {f, keep},
	} {
		if _, err := homeFiles(v, got); err == nil {
			t.Fatal("accepted unsafe configuration")
		}
	}
	for _, b := range []sandboxRecord{{SessionBound: true}, {ParentTestOperation: &sample}, {WorkspaceID: &sample}, {Volume: &runtime.VolumeBinding{}}, {NativeSnapshotID: &sample}} {
		b.ProviderKind = runtime.NativeKind
		b.Budget.InactivityAvailable = true
		if supportsSettings(b) {
			t.Fatal("unsafe binding accepted")
		}
	}
}
func TestGuestOutboundLimits(t *testing.T) {
	ok := runtime.OutboundRule{Protocol: "tcp", Target: "Allowed.lab.test", Port: 8080}
	p := runtime.OutboundPolicy{Mode: "allowlist", Allow: []runtime.OutboundRule{ok, {Protocol: "udp", Target: "10.0.0.0/24", Port: 53}, {Protocol: "icmp", Target: "10.0.0.2"}, {Protocol: "tcp", Target: "0.0.0.0/0", Port: 443}, {Protocol: "udp", Target: "0.0.0.0/0", Port: 53}, {Protocol: "icmp", Target: "0.0.0.0/0"}}}
	if err := validateOutbound(&p); err != nil || p.Allow[0].Target != "allowed.lab.test" {
		t.Fatal("missing protocol")
	}
	for _, r := range []runtime.OutboundRule{
		{Protocol: "udp", Target: "allowed.lab.test", Port: 443},
		{Protocol: "icmp", Target: "10.0.0.1", Port: 80},
		{Protocol: "tcp", Target: "10.0.0.2/24", Port: 82},
		{Protocol: "tcp", Target: "*.test", Port: 80},
		{Protocol: "tcp", Target: "example.test"},
		{Protocol: "tcp", Target: "0.0.0.0/0"},
		{Protocol: "tcp", Target: "0.0.0.0/00", Port: 443},
		{Protocol: "tcp", Target: "::/0", Port: 443},
		{Protocol: "tcp", Target: "::ffff:0.0.0.0/96", Port: 443},
		{Protocol: "tcp", Target: "::ffff:192.0.2.1", Port: 443},
		{Protocol: "tcp", Target: "0.0.0.0", Port: 443},
		{Protocol: "tcp", Target: "1.2.3.4/24", Port: 443},
	} {
		if validTarget(r) {
			t.Fatal("unsafe rule accepted")
		}
	}
	for _, v := range []runtime.OutboundPolicy{{Mode: "disabled", Deny: []runtime.OutboundRule{ok}}, {Mode: "allowlist"}, {Mode: "business", Allow: []runtime.OutboundRule{ok}}, {Mode: "allowlist", Allow: []runtime.OutboundRule{ok, ok}}} {
		if validateOutbound(&v) == nil {
			t.Fatal("unbounded policy")
		}
	}
}

type staticRow struct {
	values []any
	err    error
}

func (r staticRow) Scan(dest ...any) error {
	if r.err != nil {
		return r.err
	}
	if len(dest) != len(r.values) {
		return errors.New("column count mismatch")
	}
	for i := range dest {
		switch d := dest[i].(type) {
		case *int:
			*d = r.values[i].(int)
		case *bool:
			*d = r.values[i].(bool)
		case *string:
			*d = r.values[i].(string)
		case *time.Time:
			*d = r.values[i].(time.Time)
		case *runtime.OutboundPolicy:
			data, err := json.Marshal(r.values[i])
			if err != nil {
				return err
			}
			if err := json.Unmarshal(data, d); err != nil {
				return err
			}
		default:
			return errors.New("unsupported scan target")
		}
	}
	return nil
}

type staticQuery struct{ row pgx.Row }

func (q staticQuery) QueryRow(context.Context, string, ...any) pgx.Row { return q.row }

type sequenceQuery struct {
	rows []pgx.Row
	next int
}

func (q *sequenceQuery) QueryRow(context.Context, string, ...any) pgx.Row {
	if len(q.rows) == 0 {
		return staticRow{err: pgx.ErrNoRows}
	}
	index := q.next
	if index >= len(q.rows) {
		index = len(q.rows) - 1
	}
	q.next++
	return q.rows[index]
}

type policyProvider struct {
	runtime.Provider
	kind string
}

func (p *policyProvider) Kind() string { return p.kind }
func (p *policyProvider) ApplyGuestConfig(context.Context, runtime.Ref, runtime.GuestConfig) error {
	return nil
}

type plainProvider struct {
	runtime.Provider
	kind string
}

func (p *plainProvider) Kind() string { return p.kind }

func TestDefaultOutboundPolicy(t *testing.T) {
	ctx := context.Background()
	got, err := readProjectOutbound(ctx, staticQuery{staticRow{err: pgx.ErrNoRows}}, "tenant", "project")
	if err != nil || !got.Enabled || got.Version != 0 || got.OutboundPolicyID != OutboundPolicyPublicID || got.Outbound.Mode != "business" || got.Outbound.Allow == nil || got.Outbound.Deny == nil || len(got.Outbound.Allow)+len(got.Outbound.Deny) != 0 {
		t.Fatalf("default project outbound changed: %+v %v", got, err)
	}
	explicitPolicy := runtime.OutboundPolicy{Mode: "allowlist", Allow: []runtime.OutboundRule{{Protocol: "tcp", Target: "example.test", Port: 443}}, Deny: []runtime.OutboundRule{}}
	got, err = readProjectOutbound(ctx, staticQuery{staticRow{values: []any{3, false, explicitPolicy, ""}}}, "tenant", "project")
	if err != nil || got.Enabled || got.Version != 3 || got.OutboundPolicyID != "" || got.Outbound.Mode != "allowlist" || len(got.Outbound.Allow) != 1 {
		t.Fatalf("explicit project outbound overwritten: %+v %v", got, err)
	}
	livePolicy := runtime.OutboundPolicy{Mode: "business", Allow: []runtime.OutboundRule{}, Deny: []runtime.OutboundRule{{Protocol: "tcp", Target: "192.0.2.0/24", Port: 443}}}
	q := &sequenceQuery{rows: []pgx.Row{
		staticRow{values: []any{2, true, explicitPolicy, "outpol_custom"}},
		staticRow{values: []any{"outpol_custom", "shared", "", false, "Custom", "", 4, livePolicy, time.Now().UTC(), time.Now().UTC()}},
	}}
	got, err = readProjectOutbound(ctx, q, "tenant", "project")
	if err != nil || got.OutboundPolicyID != "outpol_custom" || got.Outbound.Mode != "business" || len(got.Outbound.Deny) != 1 || got.Outbound.Deny[0].Target != "192.0.2.0/24" {
		t.Fatalf("referenced project outbound was not resolved live: %+v %v", got, err)
	}

	projectPolicy := func(enabled bool, outbound runtime.OutboundPolicy, id string) ProjectOutbound {
		return ProjectOutbound{ProjectOutboundInput: ProjectOutboundInput{Enabled: enabled, Outbound: outbound, OutboundPolicyID: id}}
	}
	policyID, inline := defaultOutboundSelection(projectPolicy(true, defaultOutboundPolicy(), OutboundPolicyPublicID))
	if policyID != OutboundPolicyPublicID || inline != nil {
		t.Fatalf("business project default reference changed: %q %+v", policyID, inline)
	}
	policyID, inline = defaultOutboundSelection(projectPolicy(false, defaultOutboundPolicy(), OutboundPolicyPublicID))
	if policyID != OutboundPolicyOfflineID || inline != nil {
		t.Fatalf("disabled project did not select offline: %q %+v", policyID, inline)
	}
	policyID, inline = defaultOutboundSelection(projectPolicy(true, offlinePolicy(), OutboundPolicyPublicID))
	if policyID != OutboundPolicyOfflineID || inline != nil {
		t.Fatalf("disabled policy did not select offline: %q %+v", policyID, inline)
	}
	sourceAllowlist := projectPolicy(true, runtime.OutboundPolicy{Mode: "allowlist", Allow: []runtime.OutboundRule{{Protocol: "tcp", Target: "example.test", Port: 443}}, Deny: []runtime.OutboundRule{{Protocol: "udp", Target: "10.0.0.0/24", Port: 53}}}, "")
	policyID, inline = defaultOutboundSelection(sourceAllowlist)
	if policyID != "" || inline == nil || inline.Mode != "allowlist" || len(inline.Allow) != 1 || len(inline.Deny) != 1 || inline.Allow[0].Target != "example.test" {
		t.Fatalf("legacy project allowlist ceiling lost: %q %+v", policyID, inline)
	}
	inline.Allow[0].Target, inline.Deny[0].Target = "mutated.test", "10.1.0.0/24"
	if sourceAllowlist.Outbound.Allow[0].Target != "example.test" || sourceAllowlist.Outbound.Deny[0].Target != "10.0.0.0/24" {
		t.Fatal("default allowlist aliased project state")
	}
	policyID, inline = defaultOutboundSelection(projectPolicy(true, runtime.OutboundPolicy{Mode: "allowlist", Allow: []runtime.OutboundRule{{Protocol: "tcp", Target: "example.test", Port: 443}}}, "outpol_custom"))
	if policyID != "outpol_custom" || inline != nil {
		t.Fatalf("project allowlist reference lost: %q %+v", policyID, inline)
	}
	projectDeny := []runtime.OutboundRule{{Protocol: "tcp", Target: "192.0.2.0/24", Port: 443}}
	policyID, inline = defaultOutboundSelection(projectPolicy(true, runtime.OutboundPolicy{Mode: "business", Allow: []runtime.OutboundRule{}, Deny: projectDeny}, OutboundPolicyPublicID))
	if policyID != OutboundPolicyPublicID || inline != nil {
		t.Fatalf("business sandbox default inherited project deny or widened it: %q %+v", policyID, inline)
	}

	owner := "user"
	if !canDefaultGuestOutbound(&policyProvider{kind: runtime.NativeKind}, &owner, "", CreateSandbox{}) {
		t.Fatal("eligible Native sandbox not defaulted")
	}
	if canDefaultGuestOutbound(&policyProvider{kind: runtime.NativeKind}, nil, "", CreateSandbox{}) {
		t.Fatal("session or test sandbox defaulted")
	}
	if canDefaultGuestOutbound(&policyProvider{kind: runtime.NativeKind}, &owner, "workspace", CreateSandbox{}) {
		t.Fatal("workspace sandbox defaulted")
	}
	for _, action := range []string{"pause", "hibernate"} {
		if canDefaultGuestOutbound(&policyProvider{kind: runtime.NativeKind}, &owner, "", CreateSandbox{IdleAction: &action}) {
			t.Fatalf("%s sandbox defaulted", action)
		}
	}
	if canDefaultGuestOutbound(&policyProvider{kind: runtime.E2BKind}, &owner, "", CreateSandbox{}) {
		t.Fatal("E2B sandbox defaulted")
	}
	if canDefaultGuestOutbound(&plainProvider{kind: runtime.NativeKind}, &owner, "", CreateSandbox{}) {
		t.Fatal("provider without GuestConfigurator defaulted")
	}
}
