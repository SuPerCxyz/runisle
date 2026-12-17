// Deterministic UI edge cases on built assets. All requests are intercepted.
// Real host cleanup and quota are checked separately by vm-delete-https.cjs.
const assert = require("node:assert/strict");
const { chromium, expect } = require("@playwright/test");
const { resolve } = require("node:path");
const origin = "https://console.invalid";
const dist = resolve(process.env.RUNISLE_UI_DIST || __dirname+"/../dist");
const id = "vmimg_local";
const path = "/api/v1/vm-images/" + id;
const stamp = new Date().toISOString();
const vm = {
  template_revision_id: id, image_id: "local-series", revision_number: 7, name: "Example", state: "disabled",
  kind: "base", version: 1, kernel_source: "platform", actions: ["delete"], tags: ["local"], preferences: [],
  measured_tools: [{ name: "python3", version: "3.12.16" }], platform: { os: "linux", architecture: "amd64" },
  created_at: stamp, updated_at: stamp, size_bytes: 48 * 2 ** 20,
};
const entry = (key, name) => ({ image_id: "catalog-" + key, current_template_revision_id: key, name, tags: [],
  catalog_status: "enabled", version: 1, revisions: [{ template_revision_id: key, revision_number: 1,
    platform: vm.platform, artifact: { kind: "firecracker" }, declared_capabilities: [], measured_tools: [],
    verification_state: "verified" }] });
const legacy = entry("preinstalled", "Default template");
const catalog = entry(id, vm.name);
const button = (p, name) => p.getByRole("button", { name, exact: true });
const keys = new Set();
let browser, stage = "start", blocked = true, deleted = false, failed, deletes = 0, pending, current = "admin";
const change = (next) => { Object.assign(vm, next); vm.version++; };
async function route(r) {
  const req = r.request();
  const url = new URL(req.url()), p = url.pathname;
  const ok = (json, status = 200) => r.fulfill({ json, status });
  const list = (items, next_cursor = null) => ({ items, next_cursor });
  assert.equal(url.origin, origin);
  if (req.method() === "GET") {
    if (/^\/assets\/[a-zA-Z0-9_-]+\.(js|css)$/.test(p)) return r.fulfill({ path: dist + p });
    if (p.startsWith("/image-catalog") || p === "/templates/old") return r.fulfill({ path: dist + "/index.html" });
    if (p === "/api/v1/auth/session") return ok({ user_id: "local", tenant_id: "tenant", role: current, username: "local",
      csrf_token: "local", must_change_password: false, expires_at: new Date(Date.now() + 360000).toISOString() });
    if (p === "/api/v1/tenants/tenant") return ok({ name: "Demo" });
    if (p === "/api/v1/projects") return ok(list([]));
    if (p === "/api/v1/image-catalog") return ok(url.searchParams.get("cursor") ? list([legacy]) : list(deleted ? [] : [catalog], "last"));
    if (p === "/api/v1/image-catalog/catalog-" + id) return ok(catalog);
    if (p === "/api/v1/image-catalog/preinstalled") return ok(legacy);
    if (p === "/api/v1/vm-images") return ok({ ...list(deleted ? [] : [vm]), available: true });
    if (p === "/api/v1/vm-images/import-options" && current === "admin")
      return ok({ tenant_remaining_bytes: 2 ** 30, reservation_available_bytes: 2 ** 30, kernels: [] });
    if (p === path + "/deletion" && current === "admin")
      return ok({ ...vm, reserved_bytes: vm.size_bytes, has_artifact: true, allowed: !blocked, blockers: blocked ? ["sandbox", "snapshot", "dependent", "profile"] : [] });
    if (p === path) {
      if (pending === "fail") {
        pending = null;
        change({ state: "delete_failed", actions: ["delete"], error_code: "IMAGE_DELETE_FAILED" });
      } else if (pending === "success") deleted = true;
      return deleted ? ok({ code: "NOT_FOUND" }, 404) : ok(vm);
    }
  }
  if (req.method() === "DELETE" && p === path && current === "admin" && !blocked) {
    const h = await req.allHeaders();
    assert.equal(h["if-match"], JSON.stringify(String(vm.version)));
    assert.equal(h["x-csrf-token"], "local");
    assert(h["idempotency-key"] && !keys.has(h["idempotency-key"]));
    keys.add(h["idempotency-key"]);
    assert(!req.postData());
    deletes++;
    if (deletes === 1) {
      change({});
      return ok({ code: "STALE_VERSION" }, 409);
    }
    assert(deletes <= 3);
    pending = deletes === 2 ? "fail" : "success";
    change({ state: "deleting", actions: [], error_code: undefined });
    return ok(vm, 202);
  }
  throw new Error("Unexpected request " + req.method() + " " + p);
}

async function main() {
  assert(process.env.HOME.startsWith("/dev/shm/") && process.env.TMPDIR.startsWith("/dev/shm/"));
  browser = await chromium.launch({ args: ["--disable-background-networking", "--host-resolver-rules=MAP * ~NOTFOUND"] });
  const page = await browser.newPage({ locale: "zh-CN", serviceWorkers: "block", viewport: { width: 390, height: 844 } });
  page.setDefaultTimeout(8000);
  page.on("pageerror", e => { failed = e; });
  await page.route("**/*", r => route(r).catch(e => { failed = e; return r.abort(); }));
  const dialog = page.getByRole("dialog");
  const main = page.locator("main");
  stage = "merged";
  await page.goto(origin + "/templates/old");
  await expect(main.getByRole("link", { name: "Example · v7" })).toHaveCount(1);
  await expect(main).not.toContainText(/登记镜像|QEMU/);
  await main.getByRole("link", { name: legacy.name }).click();
  await expect(main).toContainText("文件不由镜像服务管理");
  await expect(button(main, "删除镜像")).toHaveCount(0);
  stage = "alias";
  await page.goto(origin + "/image-catalog/catalog-" + id);
  await expect(page).toHaveURL(origin + "/image-catalog/" + id + "?view=vm");
  await expect(button(main, "启用镜像")).toHaveCount(0);
  stage = "blockers";
  await button(main, "删除镜像").click();
  for (const term of ["沙箱", "快照", "其他镜像", "环境配置"]) await expect(dialog).toContainText(term);
  await expect(button(dialog, "确认删除")).toHaveCount(0);
  assert(await dialog.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
  blocked = false;
  await button(dialog, "刷新检查").click();
  const accept = async () => {
    await expect(button(dialog, "确认删除")).toBeDisabled();
    await dialog.getByRole("checkbox").click();
    await button(dialog, "确认删除").click();
  };
  stage = "stale";
  await accept();
  await expect(dialog).toContainText("引用或版本已变更");
  await button(dialog, "刷新检查").click();
  stage = "cleanup failure";
  await accept();
  await expect(main).toContainText("IMAGE_DELETE_FAILED");
  stage = "recovery";
  await button(main, "重试删除").click();
  await accept();
  await expect(page).toHaveURL(origin + "/image-catalog");
  await expect(main).toContainText("Default template");
  await expect(main).not.toContainText(vm.name);
  assert.equal(deletes, 3);
  stage = "missing";
  await page.goto(origin + "/image-catalog/" + id);
  await expect(main).toContainText("修订已删除或不可见");
  current = "member";
  await page.goto(origin + "/image-catalog?view=vm");
  await expect(main).toContainText("Default template");
  await expect(button(main, "导入虚拟机镜像")).toHaveCount(0);
  if (failed) throw failed;
  console.log("PASS simulated UI", browser.version(), "legacy alias, merge, blockers, stale, CSRF, retry, removal, 404");
}
main().catch(e => { console.error(stage, failed || e); process.exitCode = 1; }).finally(() => browser?.close());
