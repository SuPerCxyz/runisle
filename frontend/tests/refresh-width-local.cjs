// Local fixture check for the 90% main content width and unified page refresh button.
const assert = require("node:assert/strict");
const { chromium, expect } = require("@playwright/test");
const { resolve } = require("node:path");
const origin = "https://console.invalid";
const dist = resolve(process.env.RUNISLE_UI_DIST || __dirname + "/../dist");
const api = "/api/v1";
const project = { project_id: "project", name: "Local project", project_kind: "empty", state: "active", version: 1 };

let browser, failure, projectCalls = 0, delayNext = false;

async function route(r) {
  const req = r.request();
  const url = new URL(req.url());
  const p = url.pathname;
  assert.equal(url.origin, origin);
  if (req.method() === "GET") {
    if (/^\/assets\/[\w.-]+\.(js|css)$/.test(p)) return r.fulfill({ path: dist + p });
    if (p === "/projects") return r.fulfill({ path: dist + "/index.html" });
    if (p === api + "/auth/session") return r.fulfill({ json: { user_id: "local", tenant_id: "tenant", role: "admin", username: "local", csrf_token: "local", must_change_password: false, expires_at: new Date(Date.now() + 3600000).toISOString() } });
    if (p === api + "/tenants/tenant") return r.fulfill({ json: { name: "Local tenant" } });
    if (p === api + "/projects") {
      projectCalls++;
      if (delayNext) {
        delayNext = false;
        await new Promise((done) => setTimeout(done, 700));
      }
      return r.fulfill({ json: { items: [project], next_cursor: null } });
    }
  }
  throw Error("unexpected " + req.method() + " " + p);
}

(async () => {
  assert(process.env.HOME?.startsWith("/dev/shm/") && process.env.TMPDIR?.startsWith("/dev/shm/"));
  browser = await chromium.launch({ args: ["--disable-background-networking", "--host-resolver-rules=MAP * ~NOTFOUND"] });
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, locale: "zh-CN", serviceWorkers: "block" });
  page.setDefaultTimeout(7000);
  page.on("pageerror", (error) => { failure = error; });
  await page.route("**/*", (r) => route(r).catch((error) => { failure = error; return r.abort(); }));

  await page.goto(origin + "/projects");
  const main = page.locator("main");
  const refresh = main.getByRole("button", { name: "刷新当前页面", exact: true });
  await expect(main.getByRole("heading", { name: "项目", exact: true })).toBeVisible();
  await expect(refresh).toHaveAttribute("title", "刷新当前页面");
  await expect(main.getByRole("button", { name: /刷新/ })).toHaveCount(1);

  const geometry = async () => page.evaluate(() => {
    const main = document.querySelector("main");
    const parent = main.parentElement;
    const m = main.getBoundingClientRect(), p = parent.getBoundingClientRect();
    return {
      viewport: innerWidth,
      parentWidth: p.width,
      mainWidth: m.width,
      left: m.left - p.left,
      right: p.right - m.right,
      ratio: m.width / p.width,
      docWidth: document.documentElement.scrollWidth,
      clientWidth: document.documentElement.clientWidth,
      fontSize: getComputedStyle(document.documentElement).fontSize,
    };
  });

  const desktop = await geometry();
  assert.equal(desktop.fontSize, "17px");
  assert(Math.abs(desktop.ratio - 0.9) < 0.005, "desktop main width is not 90%: " + JSON.stringify(desktop));
  assert(Math.abs(desktop.left - desktop.right) <= 1, "desktop margins are not symmetric: " + JSON.stringify(desktop));
  assert(desktop.docWidth <= desktop.clientWidth + 1);

  // Refresh preserves the draft filter, refetches active queries, and shows progress.
  const search = main.getByRole("searchbox");
  await search.fill("keep-draft");
  const before = projectCalls;
  delayNext = true;
  const response = page.waitForResponse((r) => r.request().method() === "GET" && new URL(r.url()).pathname === api + "/projects");
  await refresh.click();
  await expect(refresh).toHaveAttribute("aria-busy", "true");
  await expect(refresh.locator("svg")).toHaveClass(/motion-safe:animate-spin/);
  await response;
  await expect.poll(() => projectCalls).toBeGreaterThan(before);
  await expect(refresh).not.toHaveAttribute("aria-busy", "true");
  assert.equal(await search.inputValue(), "keep-draft");
  assert.equal(await main.locator("tbody tr").count(), 1);
  assert.equal(await main.locator("tbody").innerText().then((text) => text.includes("Local project")), true);

  await page.setViewportSize({ width: 390, height: 844 });
  await page.waitForTimeout(250);
  const mobile = await geometry();
  assert(mobile.mainWidth <= 342.5 && mobile.mainWidth >= 341.5, "mobile width should be clamped to viewport - 48px: " + JSON.stringify(mobile));
  assert(mobile.left >= 24 && mobile.right >= 24, "mobile margins should be at least 24px: " + JSON.stringify(mobile));
  assert(Math.abs(mobile.left - mobile.right) <= 1, "mobile margins are not symmetric: " + JSON.stringify(mobile));
  assert(mobile.docWidth <= mobile.clientWidth + 1);

  if (failure) throw failure;
  console.log(JSON.stringify({ desktop, mobile, refreshCalls: projectCalls, passed: true }));
})().catch((error) => { console.error(error); process.exitCode = 1; }).finally(() => browser?.close());
