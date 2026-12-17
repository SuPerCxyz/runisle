package runtime

import (
	"testing"
	"time"
)

func TestRepositoryEndpoint(t *testing.T) {
	const host = "10.223.72.5"
	t.Setenv("RUNISLE_BUSINESS_CIDRS", "10.223.72.0/24")
	t.Setenv("RUNISLE_RESERVED_CIDRS", "")
	rule := []OutboundRule{{"tcp", host, 22}}
	p := OutboundPolicy{Mode: "allowlist", Allow: rule}
	valid := GuestConfig{Project: p, User: p, NetworkEnabled: true, LeaseUntil: time.Now().Add(time.Minute)}
	if a, e := RepositoryEndpoint(t.Context(), valid, host, 22); e != nil || a.String() != host {
		t.Fatal("authorized endpoint denied", e)
	}
	reject := func(c GuestConfig, port int) {
		t.Helper()
		if _, e := RepositoryEndpoint(t.Context(), c, host, port); e == nil {
			t.Fatal("expected denial")
		}
	}
	reject(valid, 23)
	for _, edit := range []func(*GuestConfig){
		func(c *GuestConfig) { c.NetworkEnabled = false },
		func(c *GuestConfig) { c.Project.Deny = rule }, func(c *GuestConfig) { c.User.Deny = rule },
		func(c *GuestConfig) { c.User.Mode = "disabled" }, func(c *GuestConfig) { c.Project.Mode = "disabled" },
		func(c *GuestConfig) { c.LeaseUntil = time.Now().Add(-time.Second) },
	} {
		c := valid
		edit(&c)
		reject(c, 22)
	}
	t.Setenv("RUNISLE_RESERVED_CIDRS", "10.223.72.0/24")
	reject(valid, 22)
}
