package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"runisle/internal/mcpapi"
	"runisle/internal/platform"
	"runisle/internal/runtime"
)

type settingsFixture struct {
	*inactivityFixture
	lock     sync.Mutex
	config   runtime.GuestConfig
	rejected bool
}

func (g *settingsFixture) ApplyGuestConfig(ctx context.Context, r runtime.Ref, c runtime.GuestConfig) error {
	g.lock.Lock()
	defer g.lock.Unlock()
	if _, err := g.Get(ctx, r); err != nil {
		return err
	}
	g.config = c
	if g.rejected {
		return &runtime.Error{Code: "GUEST_CONFIG_CONFLICT", Status: 409, Message: "Changed file."}
	}
	return nil
}
func (g *settingsFixture) current() runtime.GuestConfig {
	g.lock.Lock()
	defer g.lock.Unlock()
	return g.config
}
func TestPostgresGuestSettings(t *testing.T)    { runSettingsTest(t, false) }
func TestPostgresPersonalSettings(t *testing.T) { runSettingsTest(t, true) }
func runSettingsTest(t *testing.T, personal bool) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, admin, err := server.Bootstrap(ctx, platform.NewID("dual"), "Timers", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	guest := &settingsFixture{inactivityFixture: &inactivityFixture{&savedFileFixture{&protectedFileGuest{taskGuestFixture: &taskGuestFixture{instances: map[string]runtime.Instance{}}, root: root}}}}
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "timer-host", TemplateRevisionID: "timer-template", BuildRef: "sha256:" + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64), Provider: guest}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	sql := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", admin, "project", 0, map[string]any{"name": "Timers"}, 201)["project_id"].(string)
	editor := func(name string) (string, string) {
		user := requestJSON(t, server, "POST", "/api/v1/users", admin, name, 0, map[string]any{"name": name, "role": "member"}, 201)["user_id"].(string)
		sql("INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES ($1,$2,$3,'editor')", owner.TenantID, project, user)
		return user, requestJSON(t, server, "POST", "/api/v1/api-keys", admin, name+"key", 0, map[string]any{"user_id": user, "name": name, "expires_at": time.Now().Add(time.Hour)}, 201)["token"].(string)
	}
	user, token := editor("creator")
	_, other := editor("editor")
	client := connectMCP(t, ctx, mcpHTTP(server, token), mcpapi.ModernProtocol)
	adminClient := connectMCP(t, ctx, mcpHTTP(server, admin), mcpapi.LegacyProtocol)
	_, outside, err := server.Bootstrap(ctx, platform.NewID("outside"), "Another", "Other")
	if err != nil {
		t.Fatal(err)
	}
	if personal {
		profilePath := "/api/v1/me/guest-settings"
		key2 := requestJSON(t, server, "POST", "/api/v1/api-keys", admin, "second-key", 0, map[string]any{"user_id": user, "name": "second", "expires_at": time.Now().Add(time.Hour)}, 201)["token"].(string)
		me := func(k string) map[string]any { return requestJSON(t, server, "GET", profilePath, k, "", 0, nil, 200) }
		files := func(value string) []any {
			return []any{map[string]any{"path": ".gitconfig", "content": "[user]\nname = " + value + "\n"}}
		}
		vars := func(value string) []any { return []any{map[string]any{"name": "LANG", "value": value}} }
		in := map[string]any{"expected_version": 0, "idempotency_key": "profile", "home_files": files("UniqueOwner"), "variables": vars("C.UTF-8"), "enabled": true}
		for range 2 {
			if callMCP(t, ctx, client, "personal_settings_set", in, "ok", "")["version"] != float64(1) {
				t.Fatal("not idempotent")
			}
		}
		raw, _ := json.Marshal(me(key2))
		if strings.Contains(string(raw), "UniqueOwner") || strings.Contains(string(raw), "C.UTF-8") || me(key2)["version"] != float64(1) {
			t.Fatal("profile sharing or privacy failed")
		}
		for _, k := range []string{other, admin, outside} {
			if me(k)["version"] != float64(0) {
				t.Fatal("foreign profile")
			}
		}
		callMCP(t, ctx, adminClient, "personal_settings_set", map[string]any{"expected_version": 0, "idempotency_key": "root-profile", "home_files": files("DifferentOwner")}, "ok", "")
		create := callMCP(t, ctx, client, "sandbox_create", map[string]any{"project_id": project, "template_id": "timer-template", "name": "Personal", "idempotency_key": "create"}, "accepted", "")
		requireRuntimeOperation(t, server, token, create)
		id := create["resource_id"].(string)
		path := "/api/v1/sandboxes/" + id
		get := func(k string) map[string]any {
			return requestJSON(t, server, "GET", path+"/settings", k, "", 0, nil, 200)
		}
		power := func(act string) {
			requireRuntimeOperation(t, server, admin, requestJSON(t, server, "POST", path+"/"+act, admin, platform.NewID("power"), 0, map[string]any{}, 202))
		}
		check := func(value string, version int, lang string) {
			t.Helper()
			s := get(key2)
			var applied string
			if err := db.QueryRow(ctx, "select coalesce(applied_env->>'LANG','') from sandbox_personal_settings where tenant_id=$1 and sandbox_id=$2", owner.TenantID, id).Scan(&applied); err != nil || applied != lang {
				t.Fatalf("boot snapshot wrong: %v", err)
			}
			if s["inherit_personal"] != true || s["applied_personal_version"] != float64(version) || len(s["home_files"].([]any)) != 0 || s["blocks_snapshots"] != (value != "") {
				t.Fatal("inheritance changed or copied")
			}
			f := guest.current().HomeFiles
			if len(f) != 1 || !strings.Contains(f[0].Content, value) || value == "" && (f[0].Content != "" || f[0].PreviousSHA256 == "") {
				t.Fatal("wrong file delivery")
			}
		}
		check("UniqueOwner", 1, "C.UTF-8")
		if get(admin)["is_owner"] != false || get(admin)["personal_version"] != float64(0) {
			t.Fatal("admin disclosure")
		}
		for _, k := range []string{other, outside} {
			requestJSON(t, server, "GET", path, k, "", 0, nil, 404)
			rows := requestJSON(t, server, "GET", "/api/v1/sandboxes", k, "", 0, nil, 200)
			if len(rows["items"].([]any)) != 0 {
				t.Fatal("private sandbox listed")
			}
		}
		row := requestJSON(t, server, "GET", "/api/v1/sandboxes", key2, "", 0, nil, 200)["items"].([]any)[0].(map[string]any)
		if row["name"] != "Personal" || row["created_at"] == nil || row["is_owner"] != true {
			t.Fatal("missing lifecycle metadata")
		}
		requestJSON(t, server, "POST", path+"/exec", token, "reserved", 0, map[string]any{"executable": "/bin/true", "args": []any{}, "working_dir": "/workspace", "timeout_seconds": 4, "environment": map[string]any{"HOME": "/tmp"}}, 400)
		requestJSON(t, server, "POST", path+"/exec", admin, "admin-exec", 0, map[string]any{"executable": "/bin/true", "args": []any{}, "working_dir": "/workspace", "timeout_seconds": 4}, 403)
		requestJSON(t, server, "PUT", profilePath, key2, "update", 1, map[string]any{"home_files": files("NextOwner"), "variables": vars("C")}, 200)
		requestJSON(t, server, "PUT", profilePath, token, "stale", 1, map[string]any{"enabled": false}, 409)
		check("UniqueOwner", 1, "C.UTF-8")
		power("stop")
		power("start")
		check("NextOwner", 2, "C")
		requestJSON(t, server, "PUT", profilePath, key2, "disable", 2, map[string]any{"enabled": false}, 200)
		power("stop")
		power("start")
		check("", 3, "")
		requestJSON(t, server, "PUT", profilePath, key2, "enable", 3, map[string]any{"enabled": true}, 200)
		power("stop")
		power("start")
		check("NextOwner", 4, "C")
		requestJSON(t, server, "PUT", profilePath, key2, "remove", 4, map[string]any{"home_files": []any{}, "variables": []any{}}, 200)
		power("stop")
		power("start")
		check("", 5, "")
		power("stop")
		sql("delete from sandbox_personal_settings where tenant_id=$1 and sandbox_id=$2", owner.TenantID, id)
		sql("update runtime_sandboxes set inactivity_owner=null,inactivity_policy_enabled=null,idle_delete_seconds=null,idle_delete_at=null where tenant_id=$1 and id=$2", owner.TenantID, id)
		old := get(token)
		if old["is_owner"] != true || old["inherit_personal"] != false {
			t.Fatal("legacy owner not recognized or auto-adopted")
		}
		requestJSON(t, server, "PATCH", path+"/settings", token, "opt-in", int(old["version"].(float64)), map[string]any{"inherit_personal": true}, 200)
		if get(token)["inherit_personal"] != true {
			t.Fatal("legacy opt-in did not persist")
		}
		for _, k := range []string{token, key2, admin, other, outside} {
			events := requestJSON(t, server, "GET", "/api/v1/events", k, "", 0, nil, 200)
			seen := false
			for _, raw := range events["items"].([]any) {
				ev := raw.(map[string]any)
				if ev["resource_id"] == id {
					if k == other || k == outside {
						t.Fatal("sandbox identity in another user's event list")
					}
					seen = seen || ev["kind"] == "sandbox.settings.set"
				}
			}
			if seen != (k == token || k == key2 || k == admin) {
				t.Fatal("unexpected settings event visibility")
			}
		}
		requestJSON(t, server, "GET", path+"/events", other, "", 0, nil, 404)
		// The administrator may manage networking, but not re-enable a revoked principal.
		req := map[string]any{"outbound": map[string]any{"mode": "disabled"}}
		requestJSON(t, server, "PATCH", path+"/settings", admin, "network", int(get(admin)["version"].(float64)), req, 200)
		sql("DELETE FROM project_members WHERE tenant_id=$1 AND user_id=$2", owner.TenantID, user)
		restart := requestJSON(t, server, "POST", path+"/start", admin, "after-revoke", 0, map[string]any{}, 202)
		waitRuntimeOperation(t, server, admin, restart, "failed")
		if requestJSON(t, server, "GET", path, admin, "", 0, nil, 200)["state"] == "RUNNING" {
			t.Fatal("revoked user configured after administrator start")
		}
		return
	}
	ppath := "/api/v1/projects/" + project + "/outbound"
	requestJSON(t, server, "GET", ppath, outside, "", 0, nil, 404)
	defaultProject := requestJSON(t, server, "GET", ppath, token, "", 0, nil, 200)
	defaultOutbound := defaultProject["outbound"].(map[string]any)
	if defaultProject["enabled"] != true || defaultProject["version"] != float64(0) || defaultOutbound["mode"] != "business" ||
		len(defaultOutbound["allow"].([]any)) != 0 || len(defaultOutbound["deny"].([]any)) != 0 {
		t.Fatalf("unexpected default project outbound: %v", defaultProject)
	}
	policy := map[string]any{"mode": "allowlist", "allow": []any{map[string]any{"protocol": "tcp", "target": "example.test", "port": 443}}}
	files := []any{map[string]any{"path": ".pip/pip.conf", "content": "[global]\ntimeout = 5\n"}}
	box := map[string]any{"project_id": project, "template_id": "timer-template", "idempotency_key": "create", "home_files": files, "outbound": policy}
	grant := map[string]any{"project_id": project, "enabled": true, "outbound": policy, "expected_version": 0, "idempotency_key": "grant"}
	for range 2 {
		if callMCP(t, ctx, adminClient, "project_outbound_set", grant, "ok", "")["version"] != float64(1) {
			t.Fatal("non-idempotent grant")
		}
	}
	business := map[string]any{"project_id": project, "template_id": "timer-template", "idempotency_key": "no-business", "outbound": map[string]any{"mode": "business"}}
	requestJSON(t, server, "POST", "/api/v1/sandboxes", token, "no-business", 0, boxWithoutKey(business), 409)
	requestJSON(t, server, "PUT", ppath, token, "not-admin", 1, map[string]any{"enabled": false, "outbound": policy}, 403)
	create := callMCP(t, ctx, client, "sandbox_create", box, "accepted", "")
	requireRuntimeOperation(t, server, token, create)
	id := create["resource_id"].(string)
	path := "/api/v1/sandboxes/" + id
	get := func(key string) map[string]any {
		return requestJSON(t, server, "GET", path+"/settings", key, "", 0, nil, 200)
	}
	v := func() int { return int(get(token)["version"].(float64)) }
	first := guest.current()
	if len(first.HomeFiles) != 1 || !first.NetworkEnabled || first.Project.Mode != "allowlist" || first.User.Mode != "allowlist" || first.SandboxID != id || first.ProjectID != project || time.Until(first.LeaseUntil) < 0 {
		t.Fatal("unverified initial delivery")
	}
	read := callMCP(t, ctx, client, "sandbox_settings_get", map[string]any{"sandbox_id": id}, "ok", "")
	raw, _ := json.Marshal(read)
	if strings.Contains(string(raw), "timeout") || read["applied_state"] != "applied" || !read["can_edit_network"].(bool) || read["can_edit_files"].(bool) {
		t.Fatal("unsafe projection")
	}
	requestJSON(t, server, "GET", path+"/settings", other, "", 0, nil, 404)
	if peer := get(admin); peer["can_edit_files"] != false || len(peer["home_files"].([]any)) != 0 {
		t.Fatal("peer disclosed settings")
	}
	requestJSON(t, server, "GET", path+"/settings", outside, "", 0, nil, 404)
	patch := func(key, idem string, n, status int, body map[string]any) {
		t.Helper()
		requestJSON(t, server, "PATCH", path+"/settings", key, idem, n, body, status)
	}
	change := map[string]any{"home_files": []any{}}
	patch(other, "foreign", v(), 404, change)
	patch(token, "running", v(), 409, change)
	patch(token, "stale", v()+1, 409, change)
	requestJSON(t, server, "POST", path+"/hibernate", token, "no-snapshot", 0, map[string]any{}, 422)
	set := func(active bool, n int) {
		t.Helper()
		requestJSON(t, server, "PUT", ppath, admin, platform.NewID("toggle"), n, map[string]any{"enabled": active, "outbound": policy}, 200)
	}
	network := func(status int) map[string]any {
		return requestJSON(t, server, "GET", path+"/network", token, "", 0, nil, status)
	}
	if network(200)["mode"] != "restricted" {
		t.Fatal("managed policy reported as isolated")
	}
	sql("UPDATE sandbox_guest_settings SET lease_until=clock_timestamp()-interval '1 minute' WHERE tenant_id=$1 AND sandbox_id=$2", owner.TenantID, id)
	// Wait only for a real worker receipt. An expired lease must be renewed independent of activity.
	deadline := time.Now().Add(6 * time.Second)
	for !guest.current().LeaseUntil.After(first.LeaseUntil) && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	if !guest.current().LeaseUntil.After(first.LeaseUntil) {
		t.Fatal("worker did not recheck lease")
	}
	set(false, 1)
	if network(200)["mode"] != "disabled" {
		t.Fatal("suspended network still reported active")
	}
	if c := guest.current(); c.Generation <= first.Generation || c.Project.Mode != "disabled" || len(c.HomeFiles) != 0 {
		t.Fatal("did not revoke live access")
	}
	set(true, 2)
	if c := guest.current(); c.Project.Mode != "allowlist" || len(c.HomeFiles) > 0 {
		t.Fatal("re-enable failed")
	}
	sql("UPDATE project_members SET role='viewer' WHERE tenant_id=$1 AND user_id=$2", owner.TenantID, user)
	set(true, 3)
	if guest.current().Project.Mode != "disabled" || get(token)["can_manage"] != false {
		t.Fatal("revoked editor kept management or egress")
	}
	sql("UPDATE project_members SET role='editor' WHERE tenant_id=$1 AND user_id=$2", owner.TenantID, user)
	set(true, 4)
	if guest.current().Project.Mode != "allowlist" {
		t.Fatal("fresh grant not revalidated")
	}
	callMCP(t, ctx, client, "sandbox_settings_set", map[string]any{"sandbox_id": id, "expected_version": v(), "idempotency_key": "disable", "outbound": map[string]any{"mode": "disabled"}}, "ok", "")
	power := func(action string) {
		t.Helper()
		requireRuntimeOperation(t, server, token, requestJSON(t, server, "POST", path+"/"+action, token, platform.NewID("power"), 0, map[string]any{}, 202))
	}
	power("stop")
	if !get(token)["can_edit_files"].(bool) {
		t.Fatal("stop did not unlock file changes")
	}
	patch(token, "clear", v(), 200, change)
	power("start")
	if c := guest.current(); c.NetworkEnabled || len(c.HomeFiles) != 1 || c.HomeFiles[0].PreviousSHA256 != first.HomeFiles[0].SHA256 || c.HomeFiles[0].SHA256 != "" {
		t.Fatal("invalid removal delivery")
	}
	power("stop")
	patch(admin, "foreign-home", v(), 403, map[string]any{"home_files": files})
	patch(token, "restored", v(), 200, map[string]any{"home_files": files, "outbound": policy})
	guest.lock.Lock()
	guest.rejected = true
	guest.lock.Unlock()
	op := requestJSON(t, server, "POST", path+"/start", token, "busy", 0, map[string]any{}, 202)
	waitRuntimeOperation(t, server, token, op, "failed")
	if get(token)["applied_state"] != "failed" {
		t.Fatal("unconfirmed host application")
	}
	if state := requestJSON(t, server, "GET", path, admin, "", 0, nil, 200)["state"]; state == "RUNNING" {
		t.Fatal("failed delivery ran guest")
	}
	if !get(token)["can_edit_files"].(bool) {
		t.Fatal("cannot repair a failed installation after confirmed shutdown")
	}
	guest.lock.Lock()
	guest.rejected = false
	guest.lock.Unlock()
	patch(token, "repair", v(), 200, map[string]any{"home_files": files, "outbound": policy})
	power("start")
	if get(token)["applied_state"] != "applied" {
		t.Fatal("configuration did not recover")
	}
	sql("DELETE FROM project_members WHERE tenant_id=$1 AND user_id=$2", owner.TenantID, user)
	requestJSON(t, server, "GET", path+"/settings", token, "", 0, nil, 404)
	requireRuntimeOperation(t, server, admin, requestJSON(t, server, "DELETE", path, admin, "destroy", 0, map[string]any{}, 202))
	var n int
	if err := db.QueryRow(ctx, "SELECT count(*) FROM sandbox_guest_settings WHERE tenant_id=$1 AND sandbox_id=$2", owner.TenantID, id).Scan(&n); err != nil || n != 0 {
		t.Fatal("retained guest configuration")
	}
}
func TestPostgresDefaultGuestOutbound(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, admin, err := server.Bootstrap(ctx, platform.NewID("outbound"), "Defaults", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	guest := &settingsFixture{inactivityFixture: &inactivityFixture{&savedFileFixture{&protectedFileGuest{taskGuestFixture: &taskGuestFixture{instances: map[string]runtime.Instance{}}, root: root}}}}
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "outbound-host", TemplateRevisionID: "timer-template",
		BuildRef: "sha256:" + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64), Provider: guest}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	project := requestJSON(t, server, "POST", "/api/v1/projects", admin, "project", 0, map[string]any{"name": "Defaults"}, 201)["project_id"].(string)
	ppath := "/api/v1/projects/" + project + "/outbound"
	initial := requestJSON(t, server, "GET", ppath, admin, "", 0, nil, 200)
	initialOutbound := initial["outbound"].(map[string]any)
	if initial["enabled"] != true || initial["version"] != float64(0) || initial["outbound_policy_id"] != platform.OutboundPolicyPublicID || initialOutbound["mode"] != "business" ||
		len(initialOutbound["allow"].([]any)) != 0 || len(initialOutbound["deny"].([]any)) != 0 {
		t.Fatalf("unexpected default project outbound: %v", initial)
	}
	create := func(key string, fields map[string]any) string {
		t.Helper()
		if fields == nil {
			fields = map[string]any{}
		}
		fields["project_id"], fields["template_id"] = project, "timer-template"
		op := requestJSON(t, server, "POST", "/api/v1/sandboxes", admin, key, 0, fields, 202)
		requireRuntimeOperation(t, server, admin, op)
		return op["resource_id"].(string)
	}
	policyFor := func(id string) (runtime.OutboundPolicy, string) {
		t.Helper()
		var policy runtime.OutboundPolicy
		var policyID string
		if err := db.QueryRow(ctx, `SELECT policy,COALESCE(outbound_policy_id,'') FROM sandbox_guest_settings WHERE tenant_id=$1 AND sandbox_id=$2`, owner.TenantID, id).Scan(&policy, &policyID); err != nil {
			t.Fatal(err)
		}
		return policy, policyID
	}
	defaultBox := create("default", nil)
	if policy, id := policyFor(defaultBox); id != platform.OutboundPolicyPublicID || policy.Mode != "business" || policy.Allow == nil || policy.Deny == nil || len(policy.Allow)+len(policy.Deny) != 0 {
		t.Fatalf("default sandbox policy changed: %+v %q", policy, id)
	}
	if current := guest.current(); !current.NetworkEnabled || current.SandboxID != defaultBox || current.Project.Mode != "business" || current.User.Mode != "business" {
		t.Fatalf("default sandbox delivery not enabled: %+v", current)
	}
	settings := requestJSON(t, server, "GET", "/api/v1/sandboxes/"+defaultBox+"/settings", admin, "", 0, nil, 200)
	if settings["version"] != float64(1) || settings["enabled"] != true || settings["outbound"].(map[string]any)["mode"] != "business" ||
		settings["outbound_policy_id"] != platform.OutboundPolicyPublicID || settings["project_outbound_policy_id"] != platform.OutboundPolicyPublicID ||
		settings["project_outbound"].(map[string]any)["mode"] != "business" || settings["blocks_snapshots"] != false {
		t.Fatalf("default sandbox settings mismatch: %v", settings)
	}

	disabledBox := create("disabled", map[string]any{"outbound": map[string]any{"mode": "disabled"}})
	if policy, id := policyFor(disabledBox); id != "" || policy.Mode != "disabled" || len(policy.Allow)+len(policy.Deny) != 0 {
		t.Fatalf("explicit disabled policy overwritten: %+v %q", policy, id)
	}
	wildcard := map[string]any{"mode": "allowlist", "allow": []any{map[string]any{"protocol": "tcp", "target": "0.0.0.0/0", "port": 443}}}
	allowBox := create("allow", map[string]any{"outbound": wildcard})
	if policy, id := policyFor(allowBox); id != "" || policy.Mode != "allowlist" || len(policy.Allow) != 1 || policy.Allow[0].Target != "0.0.0.0/0" || policy.Allow[0].Port != 443 {
		t.Fatalf("explicit allowlist overwritten: %+v %q", policy, id)
	}
	offlineRefBox := create("offline-ref", map[string]any{"outbound_policy_id": platform.OutboundPolicyOfflineID})
	if policy, id := policyFor(offlineRefBox); id != platform.OutboundPolicyOfflineID || policy.Mode != "disabled" || len(policy.Allow)+len(policy.Deny) != 0 {
		t.Fatalf("offline policy reference overwritten: %+v %q", policy, id)
	}
	put := func(key, ifMatch string, body map[string]any, want int) map[string]any {
		t.Helper()
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, "PUT", server.URL+ppath, bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+admin)
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("Content-Type", "application/json")
		if ifMatch != "" {
			req.Header.Set("If-Match", ifMatch)
		}
		res, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != want {
			t.Fatalf("PUT project outbound wanted %d, got %d", want, res.StatusCode)
		}
		var out map[string]any
		if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	denyRule := map[string]any{"protocol": "tcp", "target": "192.0.2.0/24", "port": 443}
	updated := put("custom-business", `"0"`, map[string]any{"enabled": true, "outbound": map[string]any{"mode": "business", "allow": []any{}, "deny": []any{denyRule}}}, 200)
	if updated["version"] != float64(1) || updated["enabled"] != true || len(updated["outbound"].(map[string]any)["deny"].([]any)) != 1 {
		t.Fatalf("project default update failed: %v", updated)
	}
	customBox := create("custom-project-policy", nil)
	if policy, id := policyFor(customBox); id != platform.OutboundPolicyPublicID || policy.Mode != "business" || len(policy.Allow)+len(policy.Deny) != 0 {
		t.Fatalf("sandbox default inherited project deny: %+v %q", policy, id)
	}
	if current := guest.current(); current.SandboxID != customBox || !current.NetworkEnabled || len(current.Project.Deny) != 1 || current.Project.Deny[0].Target != "192.0.2.0/24" {
		t.Fatalf("project deny not delivered with default policy: %+v", current)
	}
	updated = put("project-allowlist", `"1"`, map[string]any{"enabled": true, "outbound": map[string]any{"mode": "allowlist", "allow": []any{map[string]any{"protocol": "tcp", "target": "example.test", "port": 443}}, "deny": []any{}}}, 200)
	if updated["version"] != float64(2) {
		t.Fatalf("project allowlist version mismatch: %v", updated)
	}
	allowDefaultBox := create("allowlist-project-default", nil)
	if policy, id := policyFor(allowDefaultBox); id != "" || policy.Mode != "allowlist" || len(policy.Allow) != 1 || policy.Allow[0].Target != "example.test" {
		t.Fatalf("sandbox did not follow project allowlist default: %+v %q", policy, id)
	}
	updated = put("project-disabled", `"2"`, map[string]any{"enabled": false, "outbound": map[string]any{"mode": "disabled", "allow": []any{}, "deny": []any{}}}, 200)
	if updated["version"] != float64(3) || updated["enabled"] != false {
		t.Fatalf("project disable version mismatch: %v", updated)
	}
	offlineBox := create("offline-project-default", nil)
	if policy, id := policyFor(offlineBox); id != platform.OutboundPolicyOfflineID || policy.Mode != "disabled" || len(policy.Allow)+len(policy.Deny) != 0 {
		t.Fatalf("disabled project default still enabled sandbox: %+v %q", policy, id)
	}
	final := requestJSON(t, server, "GET", ppath, admin, "", 0, nil, 200)
	if final["version"] != float64(3) || final["enabled"] != false || final["outbound"].(map[string]any)["mode"] != "disabled" {
		t.Fatalf("project policy final state mismatch: %v", final)
	}
}

func TestPostgresOutboundPolicyLibrary(t *testing.T) {
	dsn := os.Getenv("RUNISLE_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("requires isolated PostgreSQL")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 55*time.Second)
	defer cancel()
	server, _ := startMCPTest(t, ctx, dsn)
	owner, admin, err := server.Bootstrap(ctx, platform.NewID("outlib"), "Policies", "Admin")
	if err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	guest := &settingsFixture{inactivityFixture: &inactivityFixture{&savedFileFixture{&protectedFileGuest{taskGuestFixture: &taskGuestFixture{instances: map[string]runtime.Instance{}}, root: root}}}}
	if err := server.ConfigureRuntime(ctx, platform.RuntimeBinding{TenantID: owner.TenantID, InstanceID: "outlib-host", TemplateRevisionID: "timer-template",
		BuildRef: "sha256:" + strings.Repeat("a", 64), BuildMarkerSHA256: strings.Repeat("b", 64), Provider: guest}); err != nil {
		t.Fatal(err)
	}
	stop := runFixtureWorker(ctx, server.Service)
	defer stop()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	sql := func(query string, args ...any) {
		t.Helper()
		if _, err := db.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	project := requestJSON(t, server, "POST", "/api/v1/projects", admin, "project", 0, map[string]any{"name": "Policies"}, 201)["project_id"].(string)
	editor := func(name string) (string, string) {
		user := requestJSON(t, server, "POST", "/api/v1/users", admin, name, 0, map[string]any{"name": name, "role": "member"}, 201)["user_id"].(string)
		sql("INSERT INTO project_members(tenant_id,project_id,user_id,role) VALUES ($1,$2,$3,'editor')", owner.TenantID, project, user)
		token := requestJSON(t, server, "POST", "/api/v1/api-keys", admin, name+"key", 0, map[string]any{"user_id": user, "name": name, "expires_at": time.Now().Add(time.Hour)}, 201)["token"].(string)
		return user, token
	}
	memberID, member := editor("member")
	_, other := editor("other")
	viewerID := requestJSON(t, server, "POST", "/api/v1/users", admin, "viewer", 0, map[string]any{"name": "viewer", "role": "viewer"}, 201)["user_id"].(string)
	viewer := requestJSON(t, server, "POST", "/api/v1/api-keys", admin, "viewer-key", 0, map[string]any{"user_id": viewerID, "name": "viewer", "expires_at": time.Now().Add(time.Hour)}, 201)["token"].(string)
	memberClient := connectMCP(t, ctx, mcpHTTP(server, member), mcpapi.ModernProtocol)
	adminClient := connectMCP(t, ctx, mcpHTTP(server, admin), mcpapi.ModernProtocol)

	const policies = "/api/v1/outbound-policies"
	find := func(items []any, id string) map[string]any {
		for _, raw := range items {
			item := raw.(map[string]any)
			if item["outbound_policy_id"] == id {
				return item
			}
		}
		return nil
	}
	list := requestJSON(t, server, "GET", policies+"?limit=100", member, "", 0, nil, 200)
	items := list["items"].([]any)
	public := find(items, platform.OutboundPolicyPublicID)
	offline := find(items, platform.OutboundPolicyOfflineID)
	if len(items) != 2 || list["next_cursor"] != nil || public == nil || offline == nil ||
		public["built_in"] != true || public["scope"] != "shared" || public["version"] != float64(1) ||
		public["outbound"].(map[string]any)["mode"] != "business" || offline["outbound"].(map[string]any)["mode"] != "disabled" {
		t.Fatalf("built-in policies missing or malformed: %v", list)
	}
	wildcard := map[string]any{"mode": "allowlist", "allow": []any{map[string]any{"protocol": "tcp", "target": "0.0.0.0/0", "port": 443}}, "deny": []any{}}
	personal := requestJSON(t, server, "POST", policies, member, "member-policy", 0, map[string]any{"name": "仅 HTTPS", "description": "test", "outbound": wildcard}, 201)
	personalID := personal["outbound_policy_id"].(string)
	if personal["scope"] != "personal" || personal["owner_id"] != memberID || personal["built_in"] != false || personal["version"] != float64(1) || personal["reference_count"] != float64(0) ||
		personal["outbound"].(map[string]any)["mode"] != "allowlist" {
		t.Fatalf("member personal policy malformed: %v", personal)
	}
	requestJSON(t, server, "POST", policies, viewer, "viewer-create", 0, map[string]any{"name": "Nope", "outbound": wildcard}, 403)
	shared := requestJSON(t, server, "POST", policies, admin, "shared-policy", 0, map[string]any{"name": "共享 HTTPS", "outbound": wildcard}, 201)
	sharedID := shared["outbound_policy_id"].(string)
	if shared["scope"] != "shared" || shared["owner_id"] != "" || shared["built_in"] != false {
		t.Fatalf("admin shared policy malformed: %v", shared)
	}
	otherPolicy := requestJSON(t, server, "POST", policies, other, "other-policy", 0, map[string]any{"name": "Other", "outbound": map[string]any{"mode": "business"}}, 201)
	otherID := otherPolicy["outbound_policy_id"].(string)

	checkList := func(token string, want, absent []string) {
		t.Helper()
		page := requestJSON(t, server, "GET", policies, token, "", 0, nil, 200)
		rows := page["items"].([]any)
		for _, id := range want {
			if find(rows, id) == nil {
				t.Fatalf("list %v missing %s", token == admin, id)
			}
		}
		for _, id := range absent {
			if find(rows, id) != nil {
				t.Fatalf("list %v leaked %s", token == admin, id)
			}
		}
	}
	checkList(member, []string{platform.OutboundPolicyPublicID, platform.OutboundPolicyOfflineID, personalID, sharedID}, []string{otherID})
	checkList(admin, []string{personalID, otherID, sharedID}, nil)
	checkList(viewer, []string{platform.OutboundPolicyPublicID, platform.OutboundPolicyOfflineID, sharedID}, []string{personalID, otherID})
	requestJSON(t, server, "GET", policies+"/"+otherID, member, "", 0, nil, 404)
	requestJSON(t, server, "GET", policies+"/"+sharedID, viewer, "", 0, nil, 200)
	requestJSON(t, server, "GET", policies+"/"+personalID, viewer, "", 0, nil, 404)
	requestJSON(t, server, "GET", policies+"/"+personalID, admin, "", 0, nil, 200)
	requestJSON(t, server, "PUT", policies+"/"+sharedID, member, "member-shared-edit", 1, map[string]any{"name": "Nope", "outbound": wildcard}, 403)
	requestJSON(t, server, "PUT", policies+"/"+otherID, admin, "admin-other-edit", 1, map[string]any{"name": "Nope", "outbound": wildcard}, 403)
	requestJSON(t, server, "PUT", policies+"/"+personalID, other, "other-personal-edit", 1, map[string]any{"name": "Nope", "outbound": wildcard}, 404)

	updated := requestJSON(t, server, "PUT", policies+"/"+personalID, member, "member-update", 1, map[string]any{
		"name": "仅 HTTPS v2", "description": "", "outbound": map[string]any{"mode": "allowlist", "allow": []any{map[string]any{"protocol": "tcp", "target": "0.0.0.0/0", "port": 443}}, "deny": []any{}},
	}, 200)
	if updated["version"] != float64(2) || updated["name"] != "仅 HTTPS v2" {
		t.Fatalf("CAS update failed: %v", updated)
	}
	requestJSON(t, server, "PUT", policies+"/"+personalID, member, "member-stale", 1, map[string]any{"name": "stale", "outbound": wildcard}, 409)

	publicEdit := requestJSON(t, server, "PUT", policies+"/"+platform.OutboundPolicyPublicID, admin, "edit-public", 1, map[string]any{
		"name": "公网全放行（受限）", "description": "", "outbound": map[string]any{"mode": "business", "allow": []any{}, "deny": []any{map[string]any{"protocol": "tcp", "target": "192.0.2.0/24", "port": 443}}},
	}, 200)
	if publicEdit["version"] != float64(2) || publicEdit["built_in"] != true || publicEdit["scope"] != "shared" {
		t.Fatalf("built-in public edit failed: %v", publicEdit)
	}
	projectPolicy := requestJSON(t, server, "GET", "/api/v1/projects/"+project+"/outbound", admin, "", 0, nil, 200)
	if projectPolicy["version"] != float64(0) || projectPolicy["outbound_policy_id"] != platform.OutboundPolicyPublicID ||
		len(projectPolicy["outbound"].(map[string]any)["deny"].([]any)) != 1 {
		t.Fatalf("built-in public edit did not update default project cap: %v", projectPolicy)
	}
	if out := requestJSON(t, server, "PUT", policies+"/"+platform.OutboundPolicyOfflineID, admin, "edit-offline", 1, map[string]any{"name": "x", "outbound": wildcard}, 409); out["code"] != "OUTBOUND_POLICY_BUILT_IN" {
		t.Fatalf("built-in offline edit error mismatch: %v", out)
	}
	if out := requestJSON(t, server, "DELETE", policies+"/"+platform.OutboundPolicyPublicID, admin, "delete-public", 1, nil, 409); out["code"] != "OUTBOUND_POLICY_BUILT_IN" {
		t.Fatalf("built-in delete error mismatch: %v", out)
	}

	temp := requestJSON(t, server, "POST", policies, member, "temp-policy", 0, map[string]any{"name": "temp", "outbound": map[string]any{"mode": "disabled"}}, 201)
	tempID := temp["outbound_policy_id"].(string)
	deleted := requestJSON(t, server, "DELETE", policies+"/"+tempID, member, "temp-delete", 1, nil, 200)
	if deleted["outbound_policy_id"] != tempID || deleted["deleted"] != true {
		t.Fatalf("delete result mismatch: %v", deleted)
	}
	if replay := requestJSON(t, server, "DELETE", policies+"/"+tempID, member, "temp-delete", 1, nil, 200); replay["deleted"] != true {
		t.Fatalf("delete replay mismatch: %v", replay)
	}
	requestJSON(t, server, "DELETE", policies+"/"+tempID, member, "temp-delete-again", 1, nil, 404)

	// MCP configuration CRUD round trip.
	mcpCreated := callMCP(t, ctx, memberClient, "outbound_policy_create", map[string]any{
		"idempotency_key": "mcp-policy", "name": "MCP temp", "outbound": map[string]any{"mode": "disabled"},
	}, "ok", "")
	mcpID := mcpCreated["outbound_policy_id"].(string)
	if mcpCreated["scope"] != "personal" || mcpCreated["owner_id"] != memberID {
		t.Fatalf("MCP create scope mismatch: %v", mcpCreated)
	}
	callMCP(t, ctx, memberClient, "outbound_policy_get", map[string]any{"outbound_policy_id": mcpID}, "ok", "")
	mcpList := callMCP(t, ctx, memberClient, "outbound_policy_list", map[string]any{}, "ok", "")
	if len(mcpList["items"].([]any)) < 4 {
		t.Fatalf("MCP list missing policies: %v", mcpList)
	}
	mcpUpdated := callMCP(t, ctx, memberClient, "outbound_policy_update", map[string]any{
		"outbound_policy_id": mcpID, "expected_version": 1, "idempotency_key": "mcp-update", "name": "MCP temp 2", "outbound": map[string]any{"mode": "disabled"},
	}, "ok", "")
	if mcpUpdated["version"] != float64(2) {
		t.Fatalf("MCP update version mismatch: %v", mcpUpdated)
	}
	mcpDeleted := callMCP(t, ctx, memberClient, "outbound_policy_delete", map[string]any{
		"outbound_policy_id": mcpID, "expected_version": 2, "idempotency_key": "mcp-delete",
	}, "ok", "")
	if mcpDeleted["deleted"] != true || mcpDeleted["outbound_policy_id"] != mcpID {
		t.Fatalf("MCP delete mismatch: %v", mcpDeleted)
	}

	// Project cap references the shared policy via MCP.
	bound := callMCP(t, ctx, adminClient, "project_outbound_set", map[string]any{
		"project_id": project, "enabled": true, "outbound_policy_id": sharedID, "expected_version": 0, "idempotency_key": "project-shared",
	}, "ok", "")
	if bound["version"] != float64(1) || bound["outbound_policy_id"] != sharedID || bound["outbound"].(map[string]any)["mode"] != "allowlist" {
		t.Fatalf("project policy reference failed: %v", bound)
	}
	if out := requestJSON(t, server, "DELETE", policies+"/"+sharedID, admin, "delete-shared-inuse", 1, nil, 409); out["code"] != "OUTBOUND_POLICY_IN_USE" {
		t.Fatalf("referenced project policy delete mismatch: %v", out)
	}

	// Default sandbox follows the project allowlist reference.
	op := callMCP(t, ctx, memberClient, "sandbox_create", map[string]any{
		"project_id": project, "template_id": "timer-template", "idempotency_key": "default-ref",
	}, "accepted", "")
	requireRuntimeOperation(t, server, member, op)
	defaultBox := op["resource_id"].(string)
	settingsRow := func(id string) (runtime.OutboundPolicy, string, int64, string) {
		t.Helper()
		var policy runtime.OutboundPolicy
		var policyID, applied string
		var generation int64
		if err := db.QueryRow(ctx, `SELECT policy,COALESCE(outbound_policy_id,''),generation,applied_state FROM sandbox_guest_settings WHERE tenant_id=$1 AND sandbox_id=$2`,
			owner.TenantID, id).Scan(&policy, &policyID, &generation, &applied); err != nil {
			t.Fatal(err)
		}
		return policy, policyID, generation, applied
	}
	policy, policyID, _, _ := settingsRow(defaultBox)
	if policyID != sharedID || policy.Mode != "allowlist" || len(policy.Allow) != 1 || policy.Allow[0].Target != "0.0.0.0/0" || policy.Allow[0].Port != 443 {
		t.Fatalf("default sandbox did not follow project policy reference: %+v %q", policy, policyID)
	}
	boxSettings := requestJSON(t, server, "GET", "/api/v1/sandboxes/"+defaultBox+"/settings", member, "", 0, nil, 200)
	if boxSettings["outbound_policy_id"] != sharedID || boxSettings["project_outbound_policy_id"] != sharedID ||
		boxSettings["outbound"].(map[string]any)["mode"] != "allowlist" {
		t.Fatalf("sandbox settings reference projection mismatch: %v", boxSettings)
	}

	// Explicit personal reference is preserved; project cap intersects it.
	op = callMCP(t, ctx, memberClient, "sandbox_create", map[string]any{
		"project_id": project, "template_id": "timer-template", "outbound_policy_id": personalID, "idempotency_key": "personal-ref",
	}, "accepted", "")
	requireRuntimeOperation(t, server, member, op)
	personalBox := op["resource_id"].(string)
	policy, policyID, beforeGeneration, _ := settingsRow(personalBox)
	if policyID != personalID || policy.Mode != "allowlist" || policy.Allow[0].Target != "0.0.0.0/0" {
		t.Fatalf("explicit personal reference changed: %+v %q", policy, policyID)
	}
	if out := requestJSON(t, server, "DELETE", policies+"/"+personalID, member, "delete-personal-inuse", 2, nil, 409); out["code"] != "OUTBOUND_POLICY_IN_USE" {
		t.Fatalf("referenced sandbox policy delete mismatch: %v", out)
	}
	if out := requestJSON(t, server, "POST", "/api/v1/sandboxes", member, "foreign-personal", 0, map[string]any{
		"project_id": project, "template_id": "timer-template", "outbound_policy_id": otherID,
	}, 404); out["code"] != "NOT_FOUND" {
		t.Fatalf("other personal reference was not hidden: %v", out)
	}

	// Editing the personal config bumps generation and pushes the live rules online.
	requestJSON(t, server, "PUT", policies+"/"+personalID, member, "personal-live", 2, map[string]any{
		"name": "仅 HTTPS v3", "description": "", "outbound": map[string]any{"mode": "allowlist", "allow": []any{map[string]any{"protocol": "tcp", "target": "updated.example.test", "port": 443}}, "deny": []any{}},
	}, 200)
	_, policyID, afterGeneration, _ := settingsRow(personalBox)
	boxSettings = requestJSON(t, server, "GET", "/api/v1/sandboxes/"+personalBox+"/settings", member, "", 0, nil, 200)
	personalLive := boxSettings["outbound"].(map[string]any)
	if policyID != personalID || personalLive["mode"] != "allowlist" || len(personalLive["allow"].([]any)) != 1 ||
		personalLive["allow"].([]any)[0].(map[string]any)["target"] != "updated.example.test" || afterGeneration <= beforeGeneration {
		t.Fatalf("personal policy update did not refresh sandbox: %q %d -> %d %v", policyID, beforeGeneration, afterGeneration, boxSettings)
	}
	if current := guest.current(); current.SandboxID != personalBox || current.User.Mode != "allowlist" || current.User.Allow[0].Target != "updated.example.test" {
		t.Fatalf("running sandbox did not receive live policy: %+v", current)
	}

	// Editing the project cap config also bumps a sandbox that references a personal config.
	_, _, indirectBefore, _ := settingsRow(personalBox)
	requestJSON(t, server, "PUT", policies+"/"+sharedID, admin, "shared-live", 1, map[string]any{
		"name": "共享 HTTPS v2", "description": "", "outbound": map[string]any{"mode": "allowlist", "allow": []any{map[string]any{"protocol": "tcp", "target": "0.0.0.0/0", "port": 80}}, "deny": []any{}},
	}, 200)
	_, _, indirectAfter, _ := settingsRow(personalBox)
	if indirectAfter <= indirectBefore {
		t.Fatalf("project cap config edit did not bump indirectly referenced sandbox: %d -> %d", indirectBefore, indirectAfter)
	}
	boxSettings = requestJSON(t, server, "GET", "/api/v1/sandboxes/"+personalBox+"/settings", member, "", 0, nil, 200)
	projectLive := boxSettings["project_outbound"].(map[string]any)
	if projectLive["mode"] != "allowlist" || len(projectLive["allow"].([]any)) != 1 || projectLive["allow"].([]any)[0].(map[string]any)["port"] != float64(80) {
		t.Fatalf("project cap live resolution mismatch: %v", boxSettings)
	}

	// Explicit offline reference is allowed even under a restricted project cap.
	op = callMCP(t, ctx, memberClient, "sandbox_create", map[string]any{
		"project_id": project, "template_id": "timer-template", "outbound_policy_id": platform.OutboundPolicyOfflineID, "idempotency_key": "offline-ref",
	}, "accepted", "")
	requireRuntimeOperation(t, server, member, op)
	offlineBox := op["resource_id"].(string)
	if policy, id, _, _ := settingsRow(offlineBox); id != platform.OutboundPolicyOfflineID || policy.Mode != "disabled" {
		t.Fatalf("explicit offline reference changed: %+v %q", policy, id)
	}
}

func boxWithoutKey(in map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range in {
		if k != "idempotency_key" {
			out[k] = v
		}
	}
	return out
}
