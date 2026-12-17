// Local fixture check for snapshot/hibernate hints after default outbound support.
const assert = require("node:assert/strict");
const { resolve } = require("node:path");
const { chromium, expect } = require("@playwright/test");
const origin = "https://console.invalid";
const dist = resolve(process.env.RUNISLE_UI_DIST || __dirname + "/../dist");
const api = "/api/v1";
const now = new Date().toISOString();
const expiry = new Date(Date.now() + 3600000).toISOString();
const sandbox = {
  sandbox_id: "test", name: "Default outbound", project_id: "project", workspace_ids: [],
  runtime_instance_id: "rocky-local", provider_kind: "native_firecracker", provider_state: "running",
  template_revision_id: "vmimg_test", state: "RUNNING", guest_agent_ready: true,
  hard_expires_at: expiry, version: 1, created_at: now, is_owner: true,
  vcpu: 1, memory_mb: 192, disk_size_mb: 512,
};
const outbound = { mode: "business", allow: [], deny: [] };

let browser, failure, stage = "start", blocksSnapshots = false;

async function route(r) {
  const req = r.request(), url = new URL(req.url()), p = url.pathname;
  const ok = (json, status = 200) => r.fulfill({ json, status });
  assert.equal(url.origin, origin);
  assert.equal(req.method(), "GET");
  if (/^\/assets\/[\w.-]+\.(js|css)$/.test(p)) return r.fulfill({ path: dist + p });
  if (p === "/sandboxes/test") return r.fulfill({ path: dist + "/index.html" });
  if (p === api + "/auth/session") return ok({ user_id: "local", tenant_id: "tenant", role: "member", username: "local", csrf_token: "local", must_change_password: false, expires_at: expiry });
  if (p === api + "/tenants/tenant") return ok({ name: "Demo" });
  if (p === api + "/projects") return ok({ items: [], next_cursor: null });
  if (p === api + "/me/guest-settings") return ok({ version: 0, enabled: true, home_files: [], variables: [] });
  if (p === api + "/sandboxes/test") return ok(sandbox);
  if (p === api + "/sandboxes/test/readiness") return ok({
    desired_state: "RUNNING", guest_agent_ready: true, build_verified: true, workspace_ready: true, tools_ready: true,
    envd_version: "0.1.0", observed_at: now, supported_power_actions: ["stop", "reboot"], supported_idle_actions: [],
    runtime_budget: { inactivity_policy_available: false, max_runtime_seconds: null, idle_timeout_seconds: null, idle_action: null,
      running_elapsed_seconds: 0, runtime_limit_at: null, idle_deadline_at: null, last_activity_at: null },
  });
  if (p === api + "/sandboxes/test/settings") return ok({
    supported: true, is_owner: true, blocks_snapshots: blocksSnapshots, can_manage: true, can_edit_files: false, can_edit_network: true,
    enabled: true, version: 1, inherit_personal: false, personal_version: 0, applied_personal_version: 0,
    home_files: [], variables: [], exclude_files: [], exclude_variables: [],
    outbound_policy_id: "outpol_public", outbound, project_outbound_policy_id: "outpol_public", project_outbound: outbound,
    applied_state: "applied", nic_enabled: true,
  });
  if (p === api + "/sandboxes/test/events" || p === api + "/sandboxes/test/snapshots") return ok({ items: [], next_cursor: null });
  if (p === api + "/sandbox-artifacts") return ok({ items: [], next_cursor: null });
  if (p === api + "/sandbox-artifacts/usage") return ok({ used_bytes: 0, reserved_bytes: 0, quota_bytes: 10737418240 });
  if (p === api + "/outbound-policies") return ok({ items: [
    { outbound_policy_id: "outpol_public", name: "Public outbound", description: "", outbound, scope: "shared", built_in: true, version: 1, reference_count: 1 },
    { outbound_policy_id: "outpol_offline", name: "Offline", description: "", outbound: { mode: "disabled", allow: [], deny: [] }, scope: "shared", built_in: true, version: 1, reference_count: 0 },
  ], next_cursor: null });
  throw Error("unexpected " + p);
}

(async () => {
  assert(process.env.HOME?.startsWith("/dev/shm/") && process.env.TMPDIR?.startsWith("/dev/shm/"));
  browser = await chromium.launch({ args: ["--disable-background-networking", "--host-resolver-rules=MAP * ~NOTFOUND"] });
  const page = await browser.newPage({ viewport: { width: 1440, height: 950 }, locale: "zh-CN", serviceWorkers: "block" });
  page.setDefaultTimeout(8000);
  page.on("pageerror", error => { failure = error; });
  await page.route("**/*", r => route(r).catch(error => { failure = error; return r.abort(); }));
  const main = page.locator("main");
  stage = "default-outbound";
  await page.goto(origin + "/sandboxes/test");
  await expect(main.getByRole("heading", { name: "沙箱详情", exact: true })).toBeVisible();
  await expect(main.getByRole("button", { name: "创建完整快照", exact: true })).toBeVisible();
  await expect(main.getByRole("button", { name: "休眠", exact: true })).toBeVisible();
  await expect(main.getByRole("button", { name: "暂停计算", exact: true })).toBeVisible();
  await expect(main).not.toContainText("受管 HOME 配置文件");

  stage = "blocked";
  blocksSnapshots = true;
  await page.reload();
  await expect(main.getByRole("heading", { name: "沙箱详情", exact: true })).toBeVisible();
  await expect(main).toContainText("受管 HOME 配置文件、环境变量及不兼容配置");
  await expect(main).toContainText("默认出站、白名单或断网设置本身不阻止快照");
  await expect(main).not.toContainText("清除本机文件、变量和出站设置");
  await expect(main.getByRole("button", { name: "创建完整快照", exact: true })).toHaveCount(0);
  await expect(main.getByRole("button", { name: "休眠", exact: true })).toHaveCount(0);

  stage = "blocked-en";
  await page.evaluate(() => localStorage.setItem("runisle.language", "en"));
  await page.reload();
  await expect(main.getByRole("heading", { name: "Sandbox details", exact: true })).toBeVisible();
  await expect(main).toContainText("managed HOME files, environment variables and incompatible settings");
  await expect(main).toContainText("Default outbound, allowlist or offline settings alone do not block snapshots.");
  await expect(main).not.toContainText("clear local files, variables and network access");
  if (failure) throw failure;
  console.log("PASS default outbound snapshot/hibernate available; blocked hint removes network requirement (zh/en)");
})().catch(error => { console.error(stage, error); process.exitCode = 1; }).finally(() => browser?.close());
