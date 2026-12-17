// Read only, dedicated loopback site. Use the revision and digest from a live
// image_catalog_get call; no predetermined selection, secrets or captures.
const assert = require("node:assert/strict");
const { createHash, X509Certificate } = require("node:crypto");
const { lstatSync, readFileSync } = require("node:fs");
const { chromium, expect } = require("@playwright/test");
const origin = "https://127.0.0.1:18971";
const { RUNISLE_UI_DISPOSABLE_FIXTURE: dir, TEST_REVISION: id, TEST_METADATA_SHA256: expected } = process.env;
let browser, stage = "fixture", violation = false;

function digest(metadata) {
  // The reference client marshals a map with Go's sorted keys and HTML escaping.
  const ordered = JSON.stringify(metadata, (_, value) =>
    value && typeof value === "object" && !Array.isArray(value)
      ? Object.fromEntries(Object.keys(value).sort().map((key) => [key, value[key]])) : value);
  return createHash("sha256").update(ordered.replace(/[<>&\u2028\u2029]/g,
    (char) => "\\u" + char.charCodeAt(0).toString(16).padStart(4, "0"))).digest("hex");
}

async function main() {
  assert(!process.env.PWDEBUG && !process.env.DEBUG);
  assert(process.env.TMPDIR?.startsWith("/dev/shm/") && process.env.HOME?.startsWith("/dev/shm/"));
  assert(/^\/tmp\/[A-Za-z0-9._-]+\/[A-Za-z0-9_-]+\/ui$/.test(dir) && !dir.includes(".."));
  assert(/^vmimg_[A-Za-z0-9_-]+$/.test(id) && /^[a-f0-9]{64}$/.test(expected));
  for (const file of [dir, dir + "/member-token", dir + "/server.crt"]) {
    const stat = lstatSync(file);
    assert(stat.uid === process.getuid() && (stat.mode & 0o077) === 0 && (file === dir ? stat.isDirectory() : stat.isFile()));
  }
  const cert = new X509Certificate(readFileSync(dir + "/server.crt"));
  assert(cert.checkIP("127.0.0.1"));
  const pin = createHash("sha256").update(cert.publicKey.export({ type: "spki", format: "der" })).digest("base64");
  browser = await chromium.launch({ headless: true, args: ["--disable-background-networking", "--disable-sync", "--disable-quic",
    "--no-proxy-server", "--disable-breakpad", "--ignore-certificate-errors-spki-list=" + pin,
    "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"] });
  assert.equal(browser.version(), process.env.RUNISLE_UI_TEST_BROWSER_VERSION ?? "151.0.7922.34");
  const context = await browser.newContext({ locale: "zh-CN", serviceWorkers: "block", acceptDownloads: false });
  const denied = (route) => { violation = true; return route.abort(); };
  await context.routeWebSocket("**/*", (ws) => { violation = true; return ws.close(); });
  await context.route("**/*", async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin !== origin || request.method() !== "GET" || request.redirectedFrom()) return denied(route);
    if (url.pathname.startsWith("/api/")) {
      const h = await request.allHeaders();
      // The authenticated shell loads the project switcher on every page.
      const activeProjects = url.pathname === "/api/v1/projects" && url.searchParams.size === 2 &&
        url.searchParams.get("state") === "active" && url.searchParams.get("limit") === "200";
      if (h["x-runisle-console"] !== "1" || h.cookie ||
          (!activeProjects && !/^\/api\/v1\/(auth\/session|me|tenants\/[A-Za-z0-9_-]+|image-catalog|vm-images(?:\/vmimg_[A-Za-z0-9_-]+)?)$/.test(url.pathname)) ||
          (url.pathname !== "/api/v1/auth/session" && !h.authorization)) return denied(route);
    }
    return route.continue();
  });
  const page = await context.newPage();
  page.on("pageerror", () => { violation = true; });
  page.setDefaultTimeout(12000);
  const button = (name) => page.getByRole("button", { name, exact: true });
  const response = (suffix) => page.waitForResponse((res) => new URL(res.url()).pathname === "/api/v1/" + suffix && res.ok());
  stage = "member";
  await page.goto(origin + "/image-catalog");
  await button("使用 API Key 登录").click();
  await page.locator('input[name="key"]').fill(readFileSync(dir + "/member-token", "utf8").trim());
  const catalogs = [], lists = [];
  page.on("response", async (r) => {
    if (r.ok() && new URL(r.url()).pathname === "/api/v1/vm-images") lists.push(r.json());
    if (r.ok() && new URL(r.url()).pathname === "/api/v1/image-catalog") catalogs.push(r.json());
  });
  const [me] = await Promise.all([response("me"), button("登录").click()]);
  assert.equal((await me.json()).role, "member");
  stage = "catalog";
  await page.getByRole("searchbox", { name: "搜索镜像" }).fill(id);
  const link = page.locator('main a[href="/image-catalog/' + id + '?view=vm"]');
  await expect(link).toBeVisible();
  const revision = (await Promise.all(catalogs)).flatMap((p) => p.items).flatMap((item) => item.revisions)
    .find((r) => r.template_revision_id === id);
  const meta = revision.vm_metadata;
  assert.equal(digest(meta), expected);
  const item = (await Promise.all(lists)).flatMap((p) => p.items).find((v) => v.template_revision_id === id);
  assert.deepEqual(item.vm_metadata, meta);
  for (const name of ["登记镜像", "导入虚拟机镜像", "删除镜像"]) await expect(button(name)).toHaveCount(0);
  await expect(link).toContainText(meta.name);
  stage = "vm-detail";
  const [detail] = await Promise.all([response("vm-images/" + id), link.click()]);
  const data = await detail.json();
  assert.deepEqual(data.vm_metadata, meta);
  assert(!data.source && !data.kernel && !data.actions.includes("edit"));
  const mainView = page.locator("main");
  await expect(mainView.getByRole("heading", { name: meta.name, exact: true })).toBeVisible();
  for (const value of [meta.description, meta.purpose, meta.release_notes, meta.platform?.distribution,
    meta.platform?.distribution_version, meta.guest_kernel, meta.kernel_sha256, meta.rootfs_sha256,
    ...meta.tags, ...meta.preferences, ...(meta.declared_languages ?? []).map((v) => v.name + " " + v.version),
    ...meta.measured_tools.map((v) => v.name + " " + v.version)].filter(Boolean)) {
    await expect(mainView).toContainText(value);
  }
  await page.setViewportSize({ width: 390, height: 844 });
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
  await expect(button("删除镜像")).toHaveCount(0);
  await expect(button("编辑属性")).toHaveCount(0);
  await expect(button("发布镜像")).toHaveCount(0);
  assert(!violation);
  console.log("PASS", browser.version(), "member, catalog / VM list / detail, JSON matches MCP, observed tools", meta.measured_tools.length);
  await context.close();
}
main().catch((err) => {
  console.error("FAIL", stage, err.name, String(err.stack).match(/vm-metadata-https.cjs:\d+/)?.[0], "guard", violation);
  process.exitCode = 1;
}).finally(async () => browser?.close());
