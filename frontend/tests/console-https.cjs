// Dedicated disposable fixture only. The first successful run consumes its initial password.
// Run with a private tmpfs browser profile and tracing disabled.
const { chromium, expect } = require("@playwright/test");
const { randomBytes, X509Certificate, createHash } = require("node:crypto");
const { readFileSync, lstatSync, readdirSync } = require("node:fs");
const assert = require("node:assert/strict");

const origin = "https://127.0.0.1:18971";
const fixture = process.env.RUNISLE_UI_DISPOSABLE_FIXTURE;
const random = () => randomBytes(20).toString("hex");
const button = (root, name) => root.getByRole("button", { name, exact: true });
const heading = (root, name) => root.getByRole("heading", { name, exact: true }).first().waitFor();
const field = (root, name) => root.locator('input[name="' + name + '"]');
const dialog = (root) => root.getByRole("dialog");
let stage = "setup";
const check = (step) => { stage = step; console.log("checking", step); };
let browser;
const ui = require("./console-routes.cjs");
const errors = [];
const secrets = [];
let archivePath;
const denied = /\/(?:sessions|agent-tasks|agent-runs|test-[^/]+|knowledge|files|exec|executions|debug|dap|pty|terminals?|repositories|revisions|diff|exports?|imports?|manifest-signatures|sync-plans|project-bindings)(?:\/|$)/;
async function open(path = "/") {
  const context = await browser.newContext({ locale: "zh-CN", viewport: { width: 1440, height: 940 }, acceptDownloads: false, serviceWorkers: "block" });
  await context.routeWebSocket("**/*", (ws) => {
    errors.push("unexpected-websocket");
    return ws.close();
  });
  await context.route("**/*", async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    if (req.method() === "HEAD" && url.origin === origin && !req.redirectedFrom() &&
        /^\/environment-profiles\/profile_[a-z0-9]+$/.test(url.pathname)) return route.continue();
    const overviewList = req.method() === "GET" && url.pathname === "/api/v1/sandboxes" && url.search === "?limit=50";
    if (url.origin !== origin || req.redirectedFrom() ||
        (stage === "legacy-links" && !overviewList && /^\/api\/v1\/(workspaces|sandboxes)(\/|$)/.test(url.pathname)) ||
        (req.method() !== "GET" && req.method() !== "POST" && req.method() !== "PATCH" && req.method() !== "PUT") || (url.pathname.startsWith("/api/") && denied.test(url.pathname)) ||
        (req.method() !== "GET" && !(req.method() === "POST" && (url.pathname === archivePath || (stage === "restore-checkpoint" && /^\/api\/v1\/workspaces\/[^/]+\/restore$/.test(url.pathname)))) && !/^\/api\/v1\/(auth\/(login|logout|password)|users(\/[^/]+\/(password|membership))?|projects|api-keys)$/.test(url.pathname))) {
      errors.push("unexpected-route-" + stage);
      return route.abort();
    }
    if (url.pathname.startsWith("/api/")) {
      const headers = await req.allHeaders();
      const key = !!headers.authorization;
      if (headers["x-runisle-console"] !== "1" || key && (headers["x-csrf-token"] || headers.cookie) ||
          !key && !/\/auth\/(session|login)$/.test(url.pathname) && !headers["x-csrf-token"]) errors.push("auth-mode");
    }
    return route.continue();
  });
  const page = await context.newPage();
  page.setDefaultTimeout(7500);
  page.on("download", () => errors.push("unexpected-download"));
  page.on("pageerror", () => errors.push("pageerror"));
  page.on("response", (res) => {
    if (res.status() === 404 && res.url().endsWith("/api/v1/hosts/missing-host")) return;
    if (res.status() >= 400 && !(res.status() === 401 || res.status() === 403 && res.url().endsWith("/auth/password"))) {
      errors.push("http-" + res.status() + "-" + stage);
    }
  });
  await page.goto(origin + path, { waitUntil: "networkidle" });
  return page;
}
async function verifyPage(page) {
  assert.equal(await page.locator('a[href]').evaluateAll((links, pattern) => links.some((a) =>
    new URL(a.href).origin !== location.origin || new RegExp(pattern).test(new URL(a.href).pathname) || new URL(a.href).pathname.startsWith("/workspaces")), denied.source), false);
  assert.equal(await page.evaluate(() => document.documentElement.scrollWidth > innerWidth + 1), false);
  const storage = await page.evaluate(() => JSON.stringify([localStorage, sessionStorage, document.cookie]));
  assert(!secrets.some((v) => storage.includes(v)));
}
async function login(page, user, password) {
  await field(page, "username").fill(user);
  await field(page, "current").fill(password);
  await button(page, "登录").click();
}
async function change(page, current, next) {
  await field(page, "current").fill(current);
  await field(page, "next").fill(next);
  await field(page, "confirm").fill(next);
  await button(page, "保存新密码").click();
}
async function main() {
  assert(fixture && process.env.TMPDIR.startsWith("/dev/shm/") && !process.env.DEBUG);
  assert(/^\/tmp\/ri-console-[a-zA-Z0-9_-]+\/fixture$/.test(fixture));
  const output = process.env.RUNISLE_UI_PUBLIC_SCREENSHOTS;
  for (const dir of [fixture, output].filter(Boolean)) {
    const stat = lstatSync(dir);
    assert(stat.isDirectory() && stat.uid === process.getuid() && (stat.mode & 0o777) === 0o700);
  }
  if (output) assert.equal(readdirSync(output).length, 0);
  const ids = JSON.parse(readFileSync(fixture + "/ids.json", "utf8"));
  const cert = new X509Certificate(readFileSync(fixture + "/identity/server.crt"));
  const pin = createHash("sha256").update(cert.publicKey.export({ type: "spki", format: "der" })).digest("base64");
  const initial = readFileSync(fixture + "/password", "utf8").trimEnd();
  const admin = random(), next = random(), temporary = random(), member = random(), reset = random();
  const username = "viewer" + random().slice(0, 8);
  const project = "resource" + random().slice(0, 8);
  secrets.push(initial, admin, next, temporary, member, reset);
  browser = await chromium.launch({ headless: true, args: [
    "--disable-background-networking", "--disable-sync", "--disable-quic", "--no-proxy-server", "--disable-breakpad",
    "--ignore-certificate-errors-spki-list=" + pin, "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1",
  ] });
  assert.equal(browser.version(), "151.0.7922.34");
  check("password-default-error");
  const page = await open();
  await heading(page, "登录控制台");
  assert.equal(await field(page, "current").inputValue(), "");
  assert.equal(await field(page, "username").inputValue(), "");
  await ui.capture(page, "login", secrets);
  await page.setViewportSize({ width: 390, height: 844 });
  await ui.theme(page, "深色");
  await verifyPage(page);
  await ui.capture(page, "login-mobile", secrets);
  await ui.theme(page, "浅色");
  await page.setViewportSize({ width: 1440, height: 940 });
  await login(page, "admin", random());
  await page.getByText("用户名或密码不正确。").waitFor();
  check("forced-change");
  await login(page, "admin", initial);
  await heading(page, "首次登录，请修改密码");
  await page.reload();
  await heading(page, "首次登录，请修改密码");
  await change(page, initial, "short");
  await page.getByText("密码格式不符合要求。").waitFor();
  await change(page, initial, admin);
  await heading(page, "登录控制台");
  check("restore-self-change");
  await login(page, "admin", admin);
  await heading(page, "运行总览");
  await page.reload({ waitUntil: "networkidle" });
  await heading(page, "运行总览");
  await verifyPage(page);
  await ui.capture(page, "overview", secrets);
  check("desktop-navigation");
  await ui.navigation(page);
  check("loading-outage-retry");
  await ui.outage(page);
  check("restore-checkpoint");
  await ui.recovery(page, ids);
  await expect(page).toHaveURL(origin + "/projects/" + ids.project);
  check("self-password");
  await ui.account(page, "修改密码");
  await change(page, random(), next);
  await page.getByText("当前密码不正确。").waitFor();
  await change(page, admin, next);
  await heading(page, "登录控制台");
  check("password-return-path");
  await login(page, "admin", next);
  await expect(page).toHaveURL(origin + "/projects/" + ids.project);
  await heading(page, "Release validation");
  check("create-member");
  await page.locator('a[href="/users"]').first().click();
  await button(page, "添加成员").click();
  await expect(dialog(page).getByLabel("成员名称")).toBeFocused();
  await ui.capture(page, "member-dialog", secrets);
  await dialog(page).getByLabel("成员名称").fill(username);
  await button(dialog(page), "创建成员").click();
  const row = page.getByRole("table", { name: "成员列表" }).getByRole("row").filter({ hasText: username });
  const configure = async (label, password) => {
    await button(row, label).click();
    await field(dialog(page), "username").fill(username);
    await field(dialog(page), "next").fill(password);
    await field(dialog(page), "confirm").fill(password);
    await button(dialog(page), "保存登录设置").click();
    await dialog(page).waitFor({ state: "hidden" });
  };
  check("configure-member");
  await configure("设置登录", temporary);
  await button(row, "重置密码").waitFor();
  const viewer = await open();
  await login(viewer, username, temporary);
  await heading(viewer, "首次登录，请修改密码");
  await change(viewer, temporary, member);
  await heading(viewer, "登录控制台");
  await login(viewer, username, member);
  await heading(viewer, "运行总览");
  assert.equal(await viewer.locator('a[href="/users"]').count(), 0);
  await viewer.keyboard.press("Control+k");
  const search = dialog(viewer).getByRole("combobox");
  await expect(search).toBeFocused();
  await expect(dialog(viewer).getByRole("option", { name: /项目/ })).toBeVisible();
  await expect(dialog(viewer).getByRole("option", { name: /成员与角色/ })).toHaveCount(0);
  await viewer.keyboard.press("Escape");
  check("admin-reset-login-invalidated");
  await page.reload({ waitUntil: "networkidle" });
  await configure("重置密码", reset);
  await viewer.locator('a[href="/projects"]').first().click();
  await heading(viewer, "登录控制台");
  await viewer.getByText("登录已过期，请重新验证。").waitFor();
  await login(viewer, username, reset);
  await heading(viewer, "首次登录，请修改密码");
  await button(viewer, "退出登录").click();
  await button(viewer.getByRole("alertdialog"), "退出登录").click();
  await heading(viewer, "登录控制台");
  await viewer.context().close();
  check("api-key-compatibility");
  await row.getByRole("link", { name: "管理密钥" }).click();
  await button(page, "签发密钥").click();
  await dialog(page).getByLabel("密钥名称").fill("fixture");
  await dialog(page).getByLabel("到期时间（本地时间）").click();
  // Use the browser's own local calendar, including the last day of the month.
  const tomorrow = await page.evaluate(() => {
    const d = new Date();
    d.setDate(d.getDate() + 1);
    return d.toLocaleDateString();
  });
  const date = page.locator('button[data-day="' + tomorrow + '"]');
  if (!(await date.count())) await page.locator(".rdp-button_next").click();
  await date.click();
  await dialog(page).getByLabel("本地时间", { exact: true }).fill("12:00:00");
  await button(dialog(page), "签发 API 密钥").click();
  const key = await dialog(page).getByLabel("一次性显示的密钥").inputValue();
  secrets.push(key);
  await button(dialog(page), "关闭回执").click();
  const legacy = await open();
  await button(legacy, "使用 API Key 登录").click();
  await field(legacy, "key").fill(key);
  await button(legacy, "登录").click();
  await heading(legacy, "运行总览");
  await verifyPage(legacy);
  await legacy.locator('a[href="/projects"]').first().click();
  await heading(legacy, "项目");
  assert.equal(await button(legacy, "新建项目").count(), 0);
  check("member-role");
  await page.goto(origin + "/users");
  await button(row, "修改角色").click();
  await dialog(page).getByRole("combobox").click();
  await page.getByRole("option", { name: "成员", exact: true }).click();
  await button(dialog(page), "保存角色").click();
  await row.getByText("成员", { exact: true }).waitFor();
  await legacy.reload({ waitUntil: "networkidle" });
  await heading(legacy, "登录控制台");
  await button(legacy, "使用 API Key 登录").click();
  await field(legacy, "key").fill(key);
  await button(legacy, "登录").click();
  await button(legacy, "新建项目").waitFor();
  assert.equal(await legacy.locator('a[href="/users"]').count(), 0);
  await ui.signOut(legacy);
  await heading(legacy, "登录控制台");
  await legacy.context().close();
  check("disabled-membership");
  await page.goto(origin + "/users", { waitUntil: "networkidle" });
  await button(row, "停用成员").click();
  await button(dialog(page), "确认停用成员").click();
  await button(row, "恢复成员").waitFor();
  assert.equal(await button(row, "重置密码").count(), 0);
  const disabled = await open();
  await login(disabled, username, reset);
  await disabled.getByText("用户名或密码不正确。").waitFor();
  await button(disabled, "使用 API Key 登录").click();
  await field(disabled, "key").fill(key);
  await button(disabled, "登录").click();
  await disabled.getByRole("alert").first().waitFor();
  await disabled.context().close();
  await ui.routes(page, ids, check, verifyPage, secrets);
  check("resource-create-refresh");
  await page.goto(origin + "/projects");
  await button(page, "新建项目").click();
  await dialog(page).getByLabel("项目名称").fill(project);
  await button(dialog(page), "新建项目").click();
  await heading(page, project);
  const projectPath = new URL(page.url()).pathname;
  await page.reload({ waitUntil: "networkidle" });
  await heading(page, project);
  await verifyPage(page);
  check("operation-controls");
  assert(/^\/projects\/prj_[a-z0-9]+$/.test(projectPath));
  archivePath = "/api/v1" + projectPath + "/archive";
  await button(page, "归档").click();
  const accepted = page.waitForResponse((res) => res.url() === origin + archivePath && res.request().method() === "POST");
  await button(dialog(page), "归档项目").click();
  const receipt = await accepted;
  archivePath = undefined;
  assert.equal(receipt.status(), 202);
  const { operation_id: operationID } = await receipt.json();
  assert(/^op_[a-z0-9]+$/.test(operationID));
  await heading(page, "操作详情");
  const projected = page.waitForResponse((res) => res.url() === origin + "/api/v1/operations/" + operationID);
  await button(page, "刷新").click();
  const metadata = await (await projected).json();
  assert(metadata.operation_id === operationID && metadata.state === "pending");
  assert(metadata.can_cancel === false && metadata.can_retry === false);
  assert(!("result_source_import" in metadata) && !("error_message" in metadata));
  assert.equal(await button(page, "取消操作").count(), 0);
  assert.equal(await button(page, "重试操作").count(), 0);
  check("legacy-links");
  for (const path of ["/knowledge", "/workspaces/demo", "/sessions", "/agent-tasks/demo", "/test-plans", "/test-runs/demo",
      projectPath + "/test-targets", projectPath + "/test-runs/example", projectPath + "/sessions"]) {
    await page.goto(origin + path, { waitUntil: "networkidle" });
    assert(["/overview", "/projects", "/sandboxes"].includes(new URL(page.url()).pathname));
    await verifyPage(page);
  }
  check("configuration-and-resource-pages");
  const catalogue = page.waitForResponse((response) => response.url() === origin + "/api/v1/mcp/tools");
  await page.goto(origin + "/mcp-console", { waitUntil: "networkidle" });
  const config = await (await catalogue).json();
  assert(Array.isArray(config.protocol_versions) && !("tools" in config));
  await heading(page, "MCP 连接");
  await page.getByText("18898", { exact: true }).waitFor();
  await page.getByText("/mcp", { exact: true }).waitFor();
  await verifyPage(page);
  await page.goto(origin + "/sandboxes", { waitUntil: "networkidle" });
  await heading(page, "沙箱");
  await page.getByRole("link", { name: ids.sandbox }).first().waitFor();
  await verifyPage(page);
  check("mobile-theme-language");
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto(origin + "/overview", { waitUntil: "networkidle" });
  await ui.theme(page, "深色");
  await button(page, "切换至英文").click();
  await heading(page, "Operations overview");
  await verifyPage(page);
  assert(await page.locator("html.dark").count());
  await button(page, "Toggle navigation").click();
  await page.getByRole("dialog").locator('a[href="/sandboxes"]').click();
  await heading(page, "Sandboxes");
  await verifyPage(page);
  check("logout");
  await page.route(origin + "/api/v1/auth/logout", route => route.abort(), { times: 1 });
  await ui.signOut(page, true);
  await page.getByText(/Sign-out was not confirmed/).waitFor();
  await button(page, "Try again").click();
  await heading(page, "Sign in to the console");
  await page.reload({ waitUntil: "networkidle" });
  await heading(page, "Sign in to the console");
  await verifyPage(page);
  assert.equal(errors.length, 0);
  console.log("console-https passed");
}
main().catch((error) => {
  console.error("console-https failed", stage, error.name, error.stack?.match(/console-(?:https|routes).cjs:\d+/)?.[0], errors.slice(0, 6));
  process.exitCode = 1;
}).finally(async () => { await browser?.close(); });
