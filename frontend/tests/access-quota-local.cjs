// Local fixture check for member artifact quota display, validation and CAS update.
const assert = require("node:assert/strict");
const { resolve } = require("node:path");
const { chromium, expect } = require("@playwright/test");
const origin = "https://console.invalid";
const dist = resolve(process.env.RUNISLE_UI_DIST || __dirname + "/../dist");
const api = "/api/v1";
const expiry = new Date(Date.now() + 3600000).toISOString();
const members = [
  { user_id: "user_member", name: "Test member", role: "member", version: 3, revoked_at: null, artifact_quota_bytes: 10737418240 },
  { user_id: "user_viewer", name: "Disabled member", role: "viewer", version: 5, revoked_at: new Date().toISOString() },
];
let browser, failure, stage = "start", lastPatch;

async function route(r) {
  const req = r.request(), url = new URL(req.url()), p = url.pathname, method = req.method();
  const ok = (json, status = 200) => r.fulfill({ json, status });
  assert.equal(url.origin, origin);
  if (method === "GET") {
    if (/^\/assets\/[\w.-]+\.(js|css)$/.test(p)) return r.fulfill({ path: dist + p });
    if (p === "/users") return r.fulfill({ path: dist + "/index.html" });
    if (p === api + "/auth/session") return ok({ user_id: "user_admin", tenant_id: "tenant", role: "admin", username: "local", csrf_token: "local", must_change_password: false, expires_at: expiry });
    if (p === api + "/tenants/tenant") return ok({ name: "Demo" });
    if (p === api + "/projects") return ok({ items: [], next_cursor: null });
    if (p === api + "/users") return ok({ items: members, next_cursor: null });
    const member = p.match(/^\/api\/v1\/users\/([\w-]+)$/);
    if (member) {
      const found = members.find(item => item.user_id === member[1]);
      return found ? ok(found) : ok({ code: "NOT_FOUND" }, 404);
    }
  }
  if (method === "PATCH") {
    const member = p.match(/^\/api\/v1\/users\/([\w-]+)\/membership$/);
    assert(member);
    const headers = await req.allHeaders();
    assert.equal(headers["x-runisle-console"], "1");
    assert.equal(headers["x-csrf-token"], "local");
    assert(headers["idempotency-key"]);
    const target = members.find(item => item.user_id === member[1]);
    assert(target);
    assert.equal(headers["if-match"], JSON.stringify(String(target.version)));
    const data = req.postDataJSON();
    lastPatch = { id: target.user_id, body: data, ifMatch: headers["if-match"], stage };
    assert.equal(typeof data.role, "string");
    assert.equal(typeof data.revoked, "boolean");
    assert(Number.isInteger(data.artifact_quota_bytes) && data.artifact_quota_bytes >= 0 && data.artifact_quota_bytes <= 10995116277760);
    target.role = data.role;
    target.revoked_at = data.revoked ? (target.revoked_at ?? new Date().toISOString()) : null;
    target.artifact_quota_bytes = data.artifact_quota_bytes;
    target.version++;
    return ok(target);
  }
  throw Error("unexpected " + method + " " + p);
}

(async () => {
  assert(process.env.HOME?.startsWith("/dev/shm/") && process.env.TMPDIR?.startsWith("/dev/shm/"));
  browser = await chromium.launch({ args: ["--disable-background-networking", "--host-resolver-rules=MAP * ~NOTFOUND"] });
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, locale: "zh-CN", serviceWorkers: "block" });
  page.setDefaultTimeout(8000);
  page.on("pageerror", error => { failure = error; });
  await page.route("**/*", r => route(r).catch(error => { failure = error; return r.abort(); }));
  await page.goto(origin + "/users");
  const main = page.locator("main"), dialog = page.getByRole("dialog");
  const btn = (root, name) => root.getByRole("button", { name, exact: true });
  await expect(main.getByRole("heading", { name: "成员与角色", exact: true })).toBeVisible();
  await expect(main.getByRole("columnheader", { name: "产物配额", exact: true })).toBeVisible();
  const rowFor = name => main.getByRole("row").filter({ hasText: name });
  stage = "edit-active";
  const memberRow = rowFor("Test member"), disabledRow = rowFor("Disabled member");
  await expect(memberRow).toContainText("10 GiB");
  await expect(disabledRow).toContainText("10 GiB");

  await btn(memberRow, "产物配额").click();
  await expect(dialog).toBeVisible();
  const quota = dialog.getByLabel("产物配额（字节）");
  await expect(quota).toHaveValue("10737418240");
  await quota.fill("-1");
  await expect(dialog.getByRole("alert")).toContainText("请输入 0 至 10995116277760 的整数");
  await expect(btn(dialog, "设置产物配额")).toBeDisabled();
  await quota.fill("10995116277761");
  await expect(btn(dialog, "设置产物配额")).toBeDisabled();
  await quota.fill("21474836480");
  await expect(dialog).toContainText("20 GiB");
  const updateMember = page.waitForResponse(r => r.request().method() === "PATCH" && new URL(r.url()).pathname === api + "/users/user_member/membership");
  await btn(dialog, "设置产物配额").click();
  assert((await updateMember).ok());
  assert.deepEqual(lastPatch.body, { role: "member", revoked: false, artifact_quota_bytes: 21474836480 });
  assert.equal(lastPatch.ifMatch, '"3"');
  await expect(dialog).toBeHidden();
  await expect(memberRow).toContainText("20 GiB");

  stage = "edit-revoked";
  await btn(disabledRow, "产物配额").click();
  await expect(dialog).toBeVisible();
  await quota.fill("0");
  await expect(dialog).toContainText("0 B");
  const updateViewer = page.waitForResponse(r => r.request().method() === "PATCH" && new URL(r.url()).pathname === api + "/users/user_viewer/membership");
  await btn(dialog, "设置产物配额").click();
  assert((await updateViewer).ok());
  assert.deepEqual(lastPatch.body, { role: "viewer", revoked: true, artifact_quota_bytes: 0 });
  assert.equal(lastPatch.ifMatch, '"5"');
  await expect(dialog).toBeHidden();
  await expect(disabledRow).toContainText("0 B");
  await expect(disabledRow).toContainText("已撤销");
  await expect(main.getByRole("button", { name: "修改角色", exact: true })).toHaveCount(1);

  await page.setViewportSize({ width: 390, height: 844 });
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
  if (failure) throw failure;
  console.log("PASS member artifact quota display, validation, role/revoked preservation and CAS PATCH");
})().catch(error => { console.error(stage, error); process.exitCode = 1; }).finally(() => browser?.close());
