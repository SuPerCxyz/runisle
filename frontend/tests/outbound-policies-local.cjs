// Local fixture checks for reusable outbound profiles, project references and permissions.
const assert = require("node:assert/strict");
const { chromium, expect } = require("@playwright/test");
const { resolve } = require("node:path");
const origin = "https://console.invalid";
const dist = resolve(process.env.RUNISLE_UI_DIST || __dirname + "/../dist");
const api = "/api/v1";
const offline = { mode: "disabled", allow: [], deny: [] };
const business = { mode: "business", allow: [], deny: [] };
const allowRule = { protocol: "tcp", target: "index.example", port: 443 };
const sharedAllow = { mode: "allowlist", allow: [allowRule], deny: [] };
const otherAllow = { mode: "allowlist", allow: [{ protocol: "tcp", target: "other.example", port: 443 }], deny: [] };

let browser, failure, role = "admin", sequence = 0, createdPolicyId = null;
let policies = [
  { outbound_policy_id: "outpol_public", name: "Public outbound", description: "Default public IPv4 outbound", outbound: business, scope: "shared", built_in: true, version: 1 },
  { outbound_policy_id: "outpol_offline", name: "Offline", description: "No outbound access", outbound: offline, scope: "shared", built_in: true, version: 1 },
  { outbound_policy_id: "outpol_shared_allow", name: "Existing allowlist", description: "Shared allowlist", outbound: sharedAllow, scope: "shared", built_in: false, owner_id: "other-admin", version: 1 },
  { outbound_policy_id: "outpol_other_personal", name: "Other personal", description: "Another user's personal profile", outbound: otherAllow, scope: "personal", built_in: false, owner_id: "other", version: 1 },
];
let grant = { version: 0, enabled: true, can_manage: true, outbound_policy_id: "outpol_public", affected_count: 0, pending_count: 0 };
const resolvePolicy = id => policies.find(item => item.outbound_policy_id === id)?.outbound ?? offline;
const visiblePolicies = () => policies
  .filter(item => role === "admin" || item.scope === "shared" || item.built_in || item.owner_id === "local")
  .map(item => ({ ...item, reference_count: grant.outbound_policy_id === item.outbound_policy_id ? 1 : 0 }));
const btn = (root, name) => root.getByRole("button", { name, exact: true });
const box = (root, name) => root.getByRole("checkbox", { name, exact: true });

async function route(r) {
  const req = r.request(), url = new URL(req.url()), p = url.pathname, method = req.method();
  const ok = (json, status = 200) => r.fulfill({ json, status });
  assert.equal(url.origin, origin);
  if (method === "GET") {
    if (/^\/assets\/[\w.-]+\.(js|css)$/.test(p)) return r.fulfill({ path: dist + p });
    if (p === "/network-policies" || p === "/sandboxes") return r.fulfill({ path: dist + "/index.html" });
    if (p === api + "/auth/session") return ok({ user_id: "local", tenant_id: "tenant", role, username: "local", csrf_token: "local", must_change_password: false, expires_at: new Date(Date.now() + 3600000).toISOString() });
    if (p === api + "/tenants/tenant") return ok({ name: "Local" });
    if (p === api + "/projects") return ok({ items: [{ name: "Local project", state: "active", project_id: "project", project_revision_manifest_id: "rev" }], next_cursor: null });
    if (p === api + "/sandboxes") return ok({ items: [], next_cursor: null });
    if (p === api + "/outbound-policies") return ok({ items: visiblePolicies(), next_cursor: null });
    const polMatch = p.match(/^\/api\/v1\/outbound-policies\/([\w-]+)$/);
    if (polMatch) {
      const item = policies.find(entry => entry.outbound_policy_id === polMatch[1]);
      return item ? ok({ ...item, reference_count: grant.outbound_policy_id === item.outbound_policy_id ? 1 : 0 }) : ok({ code: "NOT_FOUND", message: "missing" }, 404);
    }
    if (p === api + "/projects/project/outbound") return ok({ ...grant, can_manage: role === "admin", outbound: resolvePolicy(grant.outbound_policy_id) });
    throw Error("unexpected GET " + p);
  }
  const h = await req.allHeaders(), data = req.postDataJSON();
  assert.equal(h["x-runisle-console"], "1");
  assert.equal(h["x-csrf-token"], "local");
  assert(h["idempotency-key"]);
  if (method === "POST" && p === api + "/outbound-policies") {
    assert.equal(role === "viewer", false);
    assert.equal(data.name.trim().length > 0, true);
    assert.equal(typeof data.outbound.mode, "string");
    const item = {
      outbound_policy_id: "outpol_custom_" + (++sequence), name: data.name.trim(), description: data.description ?? "",
      outbound: data.outbound, scope: role === "admin" ? "shared" : "personal", built_in: false, owner_id: "local", version: 1,
    };
    policies.push(item);
    createdPolicyId = item.outbound_policy_id;
    return ok(item, 201);
  }
  if (method === "PUT" && p === api + "/projects/project/outbound") {
    assert.equal(role, "admin");
    assert.equal(h["if-match"], JSON.stringify(String(grant.version)));
    assert.equal(typeof data.enabled, "boolean");
    assert.equal(typeof data.outbound_policy_id, "string");
    assert.equal("outbound" in data, false);
    grant = { ...grant, enabled: data.enabled, outbound_policy_id: data.outbound_policy_id, version: grant.version + 1 };
    return ok({ ...grant, can_manage: true, outbound: resolvePolicy(grant.outbound_policy_id) });
  }
  const polMatch = p.match(/^\/api\/v1\/outbound-policies\/([\w-]+)$/);
  if (polMatch) {
    const item = policies.find(entry => entry.outbound_policy_id === polMatch[1]);
    assert(item);
    assert.equal(h["if-match"], JSON.stringify(String(item.version)));
    if (method === "PUT") {
      assert.equal(role === "viewer", false);
      if (item.scope === "shared") assert.equal(role, "admin");
      else assert.equal(item.owner_id, "local");
      assert.equal(data.name.trim().length > 0, true);
      item.name = data.name.trim();
      item.description = data.description ?? "";
      item.outbound = data.outbound;
      item.version++;
      return ok({ ...item, reference_count: grant.outbound_policy_id === item.outbound_policy_id ? 1 : 0 });
    }
    if (method === "DELETE") {
      assert.equal(role === "viewer", false);
      if (item.scope === "shared") assert.equal(role, "admin");
      else assert.equal(item.owner_id, "local");
      assert.equal(item.built_in, false);
      if (grant.outbound_policy_id === item.outbound_policy_id) return ok({ code: "OUTBOUND_POLICY_IN_USE", message: "Outbound policy is in use" }, 409);
      policies = policies.filter(entry => entry.outbound_policy_id !== item.outbound_policy_id);
      return ok({ outbound_policy_id: item.outbound_policy_id, deleted: true });
    }
  }
  throw Error("unexpected " + method + " " + p);
}

async function main() {
  assert(process.env.HOME?.startsWith("/dev/shm/") && process.env.TMPDIR?.startsWith("/dev/shm/"));
  browser = await chromium.launch({ args: ["--disable-background-networking", "--host-resolver-rules=MAP * ~NOTFOUND"] });
  const page = await browser.newPage({ viewport: { width: 1440, height: 950 }, locale: "zh-CN", serviceWorkers: "block" });
  page.setDefaultTimeout(7000);
  page.on("pageerror", error => { failure = error; });
  await page.route("**/*", r => route(r).catch(error => { failure = error; return r.abort(); }));
  const main = page.locator("main"), dialog = page.getByRole("dialog");
  const pick = async (locator, name) => { await locator.click(); await page.getByRole("option", { name, exact: true }).click(); };
  const fits = async locator => assert(await locator.evaluate(el => el.scrollWidth <= el.clientWidth + 1));

  await page.goto(origin + "/network-policies");
  await expect(main.getByRole("heading", { name: "网络策略", exact: true })).toBeVisible();
  await expect(main.getByText("出站配置", { exact: true })).toBeVisible();
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));

  const cardFor = text => main.locator("li").filter({ hasText: text });
  const publicCard = cardFor("公网全放行");
  await expect(publicCard).toContainText("内置");
  await expect(publicCard).toContainText("允许公网出站（排除黑名单）");
  await expect(publicCard.getByRole("button", { name: /编辑/ })).toBeVisible();
  await expect(publicCard.getByRole("button", { name: /删除/ })).toHaveCount(0);
  assert.equal(await page.evaluate(() => getComputedStyle(document.documentElement).fontSize), "17px");
  await publicCard.getByRole("button", { name: /编辑/ }).click();
  await expect(dialog.getByLabel("配置名称")).toHaveValue("Public outbound");
  await expect(dialog.getByLabel("出站模式")).toContainText("允许公网出站（排除黑名单）");
  await btn(dialog, "取消").click();
  await expect(dialog).toBeHidden();
  const offlineCard = cardFor("Offline");
  await expect(offlineCard).toContainText("内置");
  await expect(offlineCard.getByRole("button", { name: /编辑/ })).toBeVisible();
  await expect(offlineCard.getByRole("button", { name: /删除/ })).toHaveCount(0);
  const otherCard = cardFor("Other personal");
  await expect(otherCard).toBeVisible();
  await expect(otherCard.getByRole("button", { name: /编辑|删除/ })).toHaveCount(0);

  // Create shared profile; invalid CIDR rejected, 0.0.0.0/0 accepted.
  await btn(main, "新增出站配置").click();
  await dialog.getByLabel("配置名称").fill("Office allowlist");
  await dialog.getByLabel("说明（可选）").fill("Office access");
  await pick(dialog.getByLabel("出站模式"), "仅白名单");
  await btn(dialog, "添加白名单").click();
  await dialog.getByLabel("白名单 1 目标").fill("1.2.3.4/0");
  await dialog.getByLabel("白名单 1 端口").fill("443");
  await expect(dialog.getByRole("alert").filter({ hasText: "0.0.0.0/0" })).toBeVisible();
  await expect(btn(dialog, "新增出站配置")).toBeDisabled();
  await dialog.getByLabel("白名单 1 目标").fill("0.0.0.0/0");
  await expect(dialog.getByRole("alert")).toHaveCount(0);
  await expect(btn(dialog, "新增出站配置")).toBeEnabled();
  await fits(dialog);
  await btn(dialog, "新增出站配置").click();
  await expect(dialog).toBeHidden();
  assert(createdPolicyId);
  let officeCard = cardFor("Office allowlist");
  await expect(officeCard).toContainText("共享");
  await expect(officeCard).toContainText("仅白名单");
  await expect(officeCard).toContainText("0.0.0.0/0");

  // Edit shared profile.
  await officeCard.getByRole("button", { name: /编辑/ }).click();
  await dialog.getByLabel("说明（可选）").fill("Office access updated");
  await btn(dialog, "保存出站配置").click();
  await expect(dialog).toBeHidden();
  officeCard = cardFor("Office allowlist");
  await expect(officeCard).toContainText("Office access updated");

  // Admin project grant references the shared profile.
  await pick(main.getByLabel("授权项目"), "Local project");
  await expect(main).toContainText("引用配置 · 公网全放行");
  await btn(main, "编辑授权").click();
  await pick(dialog.getByLabel("出站配置"), "Office allowlist · 仅白名单");
  await box(dialog, "确认启用以上项目授权").click();
  await btn(dialog, "保存项目授权").click();
  await expect(dialog).toBeHidden();
  await expect(main).toContainText("引用配置 · Office allowlist");
  officeCard = cardFor("Office allowlist");
  await expect(officeCard).toContainText("引用 1");

  // Referenced profile cannot be deleted; friendly error shown.
  await officeCard.getByRole("button", { name: /删除/ }).click();
  await btn(dialog, "删除出站配置").click();
  await expect(dialog.getByText("该出站配置仍被项目或沙箱引用，无法删除。请先解除引用后再试。", { exact: true })).toBeVisible();
  await btn(dialog, "取消").click();
  await expect(dialog).toBeHidden();

  // Move grant back to public, then delete the shared profile.
  await btn(main, "编辑授权").click();
  await pick(dialog.getByLabel("出站配置"), "公网全放行 · 允许公网出站（排除黑名单）");
  await box(dialog, "确认启用以上项目授权").click();
  await btn(dialog, "保存项目授权").click();
  await expect(dialog).toBeHidden();
  officeCard = cardFor("Office allowlist");
  await officeCard.getByRole("button", { name: /删除/ }).click();
  await btn(dialog, "删除出站配置").click();
  await expect(dialog).toBeHidden();
  await expect(cardFor("Office allowlist")).toHaveCount(0);

  // Member can create/edit/delete own personal profile; shared profile is read-only.
  role = "member";
  await page.reload();
  await expect(main.getByRole("heading", { name: "网络策略", exact: true })).toBeVisible();
  await expect(main.getByText("项目网络授权", { exact: true })).toHaveCount(0);
  await expect(btn(main, "新增出站配置")).toBeVisible();
  const sharedCard = cardFor("Existing allowlist");
  await expect(sharedCard.getByRole("button", { name: /编辑|删除/ })).toHaveCount(0);
  await btn(main, "新增出站配置").click();
  await dialog.getByLabel("配置名称").fill("Member personal");
  await pick(dialog.getByLabel("出站模式"), "断网");
  await btn(dialog, "新增出站配置").click();
  await expect(dialog).toBeHidden();
  const personalCard = cardFor("Member personal");
  await expect(personalCard).toContainText("个人");
  await personalCard.getByRole("button", { name: /编辑/ }).click();
  await pick(dialog.getByLabel("出站模式"), "允许公网出站（排除黑名单）");
  await btn(dialog, "保存出站配置").click();
  await expect(dialog).toBeHidden();
  await expect(personalCard).toContainText("允许公网出站（排除黑名单）");
  await personalCard.getByRole("button", { name: /删除/ }).click();
  await btn(dialog, "删除出站配置").click();
  await expect(dialog).toBeHidden();
  await expect(cardFor("Member personal")).toHaveCount(0);

  // Viewer is read-only.
  role = "viewer";
  await page.reload();
  await expect(main.getByRole("heading", { name: "网络策略", exact: true })).toBeVisible();
  await expect(btn(main, "新增出站配置")).toHaveCount(0);
  await expect(cardFor("公网全放行").getByRole("button")).toHaveCount(0);
  await expect(cardFor("Existing allowlist").getByRole("button")).toHaveCount(0);
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
  if (failure) throw failure;
  console.log("PASS local outbound profile library CRUD, permissions, project reference, 0.0.0.0/0 validation and friendly in-use error");
}
main().catch(error => { console.error(failure || error); process.exitCode = 1; }).finally(() => browser?.close());
