// Opt-in, dedicated 0067 loopback station. No preexisting ID can be mutated.
// The only files read for the browser are this run's synthetic disk, disposable
// credentials and certificate. Screenshots exclude the shell, names of accounts,
// credentials, identifiers and all file fields.
const assert = require("node:assert/strict");
const { createHash, randomBytes, X509Certificate } = require("node:crypto");
const { closeSync, lstatSync, openSync, readFileSync, writeSync } = require("node:fs");
const { resolve } = require("node:path");
const { chromium, expect } = require("@playwright/test");

const origin = "https://127.0.0.1:18971";
const dir = process.env.RUNISLE_UI_DISPOSABLE_FIXTURE;
const shots = process.env.RUNISLE_UI_SHOTS;
const images = "/api/v1/vm-images";
const unique = randomBytes(6).toString("hex");
const owned = new Map();
const mib = 1024 * 1024;
let browser, journal, stage = "setup", violation = false, creating, creatingName, candidate, approved, deleted = 0;
const mark = (s) => { stage = s; console.log("check", s); };
const button = (view, name) => view.getByRole("button", { name, exact: true });
const panel = (page) => page.getByRole("dialog");
const urlPath = (r) => new URL(r.url()).pathname;
const watch = (page, method, path) => page.waitForResponse(r => r.request().method() === method && urlPath(r) === path, { timeout: 45000 });
function privatePath(path, directory = false) {
  const s = lstatSync(path);
  assert(s.uid === process.getuid() && !(s.mode & 0o077) && (directory ? s.isDirectory() : s.isFile()));
  return path;
}
async function capture(locator, file) {
  if (!shots) return;
  await expect(locator.locator('input[type="password"],input[type="file"]')).toHaveCount(0);
  await locator.screenshot({ animations: "disabled", path: shots + "/" + file + ".png",
    mask: [locator.locator("code"), locator.locator('input:not([type="search"])')], maskColor: "#94a3b8" });
}
const digest = (bytes) => createHash("sha256").update(bytes).digest("hex");
async function guard(route, member) {
  const req = route.request();
  const url = new URL(req.url());
  const path = url.pathname, method = req.method();
  assert(url.origin === origin && !req.redirectedFrom());
  if (!path.startsWith("/api/")) {
    assert(method === "GET" && /^\/(assets\/[a-zA-Z0-9_.-]+|image-catalog(?:\/[a-zA-Z0-9_-]+)?|templates\/old)$/.test(path));
    return route.continue();
  }
  const h = await req.allHeaders();
  assert(h["x-runisle-console"] === "1" && !h.cookie && !h["x-csrf-token"]);
  if (method === "GET") {
    assert(path === "/api/v1/auth/session" || h.authorization);
    assert(/^\/api\/v1\/(auth\/session|me|projects|tenants\/[\w-]+|image-catalog(?:\/[\w-]+)?|vm-images(?:\/(import-options|vmimg_[\w-]+(?:\/deletion)?))?)$/.test(path));
    if (member) assert(!path.endsWith("/deletion") && !path.endsWith("/import-options"));
    return route.continue();
  }
  assert(!member && h.authorization);
  if (method === "POST" && path === images + "/imports") {
    const d = req.postDataJSON();
    assert(creatingName && d.name === creatingName && h["idempotency-key"] && !d.image_id && !d.kernel &&
      !d.kernel_revision_id && !d.script && [16 * mib, 48 * mib].includes(d.source?.size_bytes));
    creatingName = undefined;
    return route.continue();
  }
  const [, id, action] = path.match(/^\/api\/v1\/vm-images\/(vmimg_[\w-]+)(?:\/(.+))?$/) ?? [];
  if (!owned.has(id) && creating) await creating;
  assert(owned.has(id));
  if (method === "PUT" && /^chunks\/\d+$/.test(action) && url.searchParams.get("part") === "root") {
    assert(/^[a-f0-9]{64}$/.test(h["x-chunk-sha256"]));
    return route.continue();
  }
  assert(h["if-match"] && h["idempotency-key"]);
  if (method === "POST" && ["complete", "publish", "disable", "cancel"].includes(action)) return route.continue();
  assert(method === "DELETE" && !action && id === approved && !req.postData() && h["if-match"] === JSON.stringify(String(candidate.version)));
  approved = undefined;
  deleted++;
  return route.continue();
}

async function login(member) {
  const context = await browser.newContext({ locale: "zh-CN", serviceWorkers: "block", acceptDownloads: false, viewport: { width: 1440, height: 960 } });
  await context.routeWebSocket("**/*", ws => { violation = true; return ws.close(); });
  await context.route("**/*", r => guard(r, member).catch(() => { violation = true; return r.abort(); }));
  const page = await context.newPage();
  page.setDefaultTimeout(16000);
  page.on("pageerror", () => { violation = true; });
  const res = await page.goto(origin + (member ? "/templates/old" : "/image-catalog"));
  assert(res.ok() && digest(await res.body()) === digest(readFileSync(resolve(__dirname, "../dist/index.html"))));
  await button(page, "使用 API Key 登录").click();
  await page.locator('input[name="key"]').fill(readFileSync(privatePath(dir + (member ? "/member-token" : "/admin-token")), "utf8").trim());
  const [me] = await Promise.all([watch(page, "GET", "/api/v1/me"), button(page, "登录").click()]);
  assert(me.ok() && (await me.json()).role === (member ? "member" : "admin"));
  await expect(page.getByRole("heading", { name: "镜像目录", exact: true })).toBeVisible();
  await expect(page.locator("main")).not.toContainText(/登记镜像|模板构建|派生构建|QEMU/);
  return page;
}
const link = (page, id) => page.locator('a[href="/image-catalog/' + id + '?view=vm"]');
async function quota(page) {
  const [res] = await Promise.all([watch(page, "GET", images + "/import-options"), button(page, "刷新镜像目录").click()]);
  const value = (await res.json()).tenant_remaining_bytes;
  assert(Number.isSafeInteger(value));
  return value;
}
async function submit(page, valid) {
  const d = panel(page);
  const name = (valid ? "Python 数据处理 · " : "格式检查 · ") + unique;
  await button(page, "导入虚拟机镜像").click();
  await d.getByLabel("镜像名称", { exact: true }).fill(name);
  await d.getByLabel("根盘文件", { exact: true }).setInputFiles(valid ? privatePath(dir + "/root.ext4") :
    { name: "empty.ext4", mimeType: "application/octet-stream", buffer: Buffer.alloc(16 * mib) });
  if (valid) await d.getByLabel("用途", { exact: true }).fill("Python 3.12 · 数据处理");
  creatingName = name;
  creating = watch(page, "POST", images + "/imports").then(async res => {
    assert.equal(res.status(), 201);
    const data = await res.json(), id = data.template_revision_id;
    assert(/^vmimg_[\w-]+$/.test(id) && data.name === name && data.revision_number === 1 && data.state === "uploading");
    assert(!owned.has(id));
    owned.set(id, name);
    writeSync(journal, id + "\n");
    return id;
  });
  await button(d, "上传并验证").click();
  const id = await creating;
  creating = undefined;
  await page.waitForURL(origin + "/image-catalog/" + id + "?view=vm");
  await page.locator('main [role="status"]').getByText(valid ? "已验证" : "失败", { exact: true }).first().waitFor({ timeout: 160000 });
  assert(!violation);
  return id;
}
async function action(page, id, name, key, state) {
  assert(owned.has(id));
  await button(page, name).click();
  const [res] = await Promise.all([watch(page, "POST", images + "/" + id + "/" + key), button(panel(page), name).click()]);
  assert(res.ok() && (await res.json()).state === state);
  await panel(page).waitFor({state:"hidden"});
}

async function inspect(page, id, trigger, expected) {
  const [res] = await Promise.all([watch(page, "GET", images + "/" + id + "/deletion"), button(trigger, "删除镜像").click()]);
  const info = await res.json();
  assert(res.ok() && info.name === owned.get(id) && info.template_revision_id === id && info.revision_number === 1 && info.state === expected);
  await expect(panel(page)).toContainText(info.name + " · v1");
  await expect(panel(page)).toContainText(info.reserved_bytes + " B");
  return info;
}
async function remove(page, id, expected, list, initialQuota) {
  if (list) {
    await page.locator('main a[href="/image-catalog?view=vm"]').first().click();
    await expect(link(page, id)).toBeVisible();
  }
  const row = list ? page.locator("main").getByRole("listitem").filter({ has: link(page, id) }) : page.locator("main");
  for (let i = 0; i < 5; i++) {
    candidate = await inspect(page, id, row, expected);
    if (candidate.allowed) break;
    assert.deepEqual(candidate.blockers, ["processing"]);
    await button(panel(page), "取消").click();
    if (list) await button(page, "刷新镜像目录").click();
    else await button(page, "刷新").click();
    await page.waitForTimeout(750);
  }
  assert(candidate.allowed && !candidate.blockers.length && candidate.has_artifact === (expected === "disabled"));
  console.log("preflight", expected, "reserved", candidate.reserved_bytes, "bytes");
  const d = panel(page), commit = button(d, "确认删除");
  await expect(commit).toBeDisabled();
  await d.getByRole("checkbox").click();
  await expect(commit).toBeEnabled();
  if (expected === "disabled") {
    assert(await d.evaluate(el => el.scrollWidth <= el.clientWidth + 1));
    await capture(d, "delete-mobile");
  }
  approved = id;
  const [res] = await Promise.all([watch(page, "DELETE", images + "/" + id), commit.click()]);
  const data = await res.json();
  assert(res.status() === 202 && data.template_revision_id === id && data.state === "deleting" && !approved);
  await page.waitForURL(origin + "/image-catalog", { timeout: 60000 });
  await page.getByRole("searchbox", { name: "搜索镜像" }).waitFor();
  await expect(link(page, id)).toHaveCount(0);
  const after = await quota(page);
  assert.equal(after, initialQuota);
  console.log("confirmed absent, quota restored", after);
  assert(!violation);
}
async function main() {
  assert(!process.env.PWDEBUG && !process.env.DEBUG);
  assert(process.env.TMPDIR?.startsWith("/dev/shm/") && process.env.HOME?.startsWith("/dev/shm/"));
  assert(/^\/tmp\/ri-067\.[a-zA-Z0-9_-]+\/fixture$/.test(dir));
  privatePath(dir, true);
  if (shots) privatePath(shots, true);
  assert.equal(lstatSync(privatePath(dir + "/root.ext4")).size, 48 * mib);
  const cert = new X509Certificate(readFileSync(privatePath(dir + "/server.crt")));
  assert(cert.checkIP("127.0.0.1"));
  const pin = createHash("sha256").update(cert.publicKey.export({ type: "spki", format: "der" })).digest("base64");
  browser = await chromium.launch({ headless: true, args: ["--disable-background-networking", "--disable-sync", "--disable-quic",
    "--no-proxy-server", "--disable-breakpad", "--ignore-certificate-errors-spki-list=" + pin,
    "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"] });
  assert.equal(browser.version(), process.env.RUNISLE_UI_TEST_BROWSER_VERSION ?? "151.0.7922.34");
  console.log("Chromium", browser.version());
  mark("admin");
  const page = await login(false);
  const main = page.locator("main");
  await expect(main).toContainText("Firecracker");
  const before = await quota(page);
  console.log("initial quota", before);
  journal = openSync(dir + "/ui-created", "wx", 0o600);
  mark("platform-import");
  const id = await submit(page, true);
  await button(page, "发布镜像").waitFor({ timeout: 20000 });
  await action(page, id, "发布镜像", "publish", "published");
  mark("member");
  const member = await login(true);
  await expect(link(member, id)).toHaveCount(1);
  for (const name of ["导入虚拟机镜像","删除镜像"]) await expect(button(member, name)).toHaveCount(0);
  await link(member, id).click();
  await expect(member.getByRole("heading", {name:owned.get(id),exact:true})).toBeVisible();
  await expect(button(member, "删除镜像")).toHaveCount(0);
  await member.context().close();
  mark("protected");
  await page.locator('main a[href="/image-catalog?view=vm"]').first().click();
  await expect(link(page, id)).toHaveCount(1);
  assert.equal(before - await quota(page), 48 * mib);
  await capture(main, "catalog");
  const item = main.getByRole("listitem").filter({ has: link(page, id) });
  const state = await inspect(page, id, item, "published");
  assert(!state.allowed && state.blockers.includes("published"));
  await expect(panel(page)).toContainText("请先在详情中禁用");
  await expect(button(panel(page), "确认删除")).toHaveCount(0);
  await capture(panel(page), "delete-blocked");
  await button(panel(page), "取消").click();
  await link(page, id).click();
  await action(page, id, "禁用镜像", "disable", "disabled");
  mark("mobile-delete");
  await page.setViewportSize({width:390,height:844});
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
  await remove(page, id, "disabled", true, before);
  await page.setViewportSize({width:1440,height:960});
  await capture(main, "delete-complete");
  mark("failure-cancel");
  const failed = await submit(page, false);
  await button(page, "取消任务").waitFor({ timeout: 20000 });
  await expect(button(page, "重试任务")).toBeVisible();
  const info = await inspect(page, failed, main, "failed");
  assert(info.allowed && !info.has_artifact);
  await button(panel(page), "取消").click();
  await action(page, failed, "取消任务", "cancel", "cancelled");
  await remove(page, failed, "cancelled", false, before);
  assert.equal(deleted, 2);
  assert(!violation);
  console.log("PASS two owned revisions, restored quota, no protected or member deletion");
}
main().catch(e => {
  console.error("FAIL",stage,e.name,String(e.stack).match(/vm-delete-https.cjs:\d+/)?.[0],"guard",violation);
  process.exitCode = 1;
}).finally(async () => { if (journal !== undefined) closeSync(journal); await browser?.close(); });

