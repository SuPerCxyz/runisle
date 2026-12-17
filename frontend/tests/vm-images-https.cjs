// Targeted VM image acceptance, only on a dedicated disposable KVM fixture.
// No traces, unmasked screenshots, request bodies, response dumps or credentials in reports.
const { chromium, expect } = require("@playwright/test");
const { createHash, randomBytes, X509Certificate } = require("node:crypto");
const { lstatSync, readFileSync } = require("node:fs");
const assert = require("node:assert/strict");

const fixture = process.env.RUNISLE_UI_DISPOSABLE_FIXTURE;
const origin = "https://127.0.0.1:18971";
const useKey = process.argv.includes("--disposable-key");
const preview = process.argv.includes("--preview-import");
const retain = process.argv.includes("--retain-for-mcp");
const pair = process.argv.find((arg) => arg.startsWith("--pair="))?.slice(7);
const resumePair = process.argv.find((arg) => arg.startsWith("--resume-pair="))?.slice(14);
const screenshots = process.env.RUNISLE_UI_PUBLIC_SCREENSHOTS;
async function capture(root, title) {
  if (!screenshots) return;
  const info = lstatSync(screenshots);
  assert(info.isDirectory() && info.uid === process.getuid() && (info.mode & 0o777) === 0o700);
  assert.equal(await root.locator('input[type=password]').count(), 0);
  await root.screenshot({ path: screenshots + "/" + title + ".png", animations: "disabled", maskColor: "#8b99ac", mask: [
    root.locator("code"), root.locator("dd").filter({hasText:/^(vmimg_|vmseries_|prj_|runtime_|host_)/}),
    root.locator("input"), root.locator("textarea"),
    ...(pair ? [root.locator("dd").filter({ hasNotText: /^(自带内核|平台内核|基础镜像|v1)$/ }), root.locator("h1")] : [])
  ] });
}
const root = "/api/v1/";
const images = root + "vm-images";
const roleRun = process.argv.find((arg) => arg.startsWith("--roles-for="))?.slice(12);
const roleName = "vmcheck" + randomBytes(6).toString("hex");
let testUser;
const finish = process.argv.find((arg) => arg.startsWith("--finish-revision="))?.split("=")[1];
const unique = finish ?? roleRun ?? resumePair ?? randomBytes(8).toString("hex");
const projectName = "vm-project-" + unique;
const sharedTag = "uitest" + randomBytes(10).toString("hex");
const baseName = "vm-base-" + unique;
const reusedName = "vm-reuse-" + unique;
const dialog = (page) => page.getByRole("dialog");
const button = (page, name) => page.getByRole("button", { name, exact: true });
const field = (page, name) => page.getByLabel(name, { exact: true });
const input = (page, name) => page.locator('input[name="' + name + '"]');
const path = (res) => new URL(res.url()).pathname;
const owned = new Set();
let creating, project, sandbox, browser, stage = "setup", violation = false;
const mark = (step) => { stage = step; console.log("checking", stage); };
const abort = (route) => { console.error("blocked", route.request().method(), new URL(route.request().url()).pathname.split("/").slice(1,4).map((p)=>/^[a-z-]{1,32}$/.test(p)?p:"redacted").join("/")); violation = true; return route.abort(); };
const apiErrors = new Set();
const sent = new Set();
let pausePart = false;
let notifyHeld;
const held = new Promise((resolve) => { notifyHeld = resolve; });
let release;
const releasing = new Promise((resolve) => { release = resolve; });

function privateFile(name) {
  const file = fixture + "/" + name;
  const stat = lstatSync(file);
  assert(stat.isFile() && stat.uid === process.getuid() && (stat.mode & 0o077) === 0);
  return readFileSync(file, "utf8").trimEnd();
}

async function guard(route, secondary = false) {
  const req = route.request();
  const url = new URL(req.url());
  const method = req.method();
  const p = url.pathname;
  if (url.origin !== origin || req.redirectedFrom() || url.username || url.password) return abort(route);
  if (!p.startsWith(root)) return method === "GET" ? route.continue() : abort(route);
  const headers = await req.allHeaders();
  if (headers["x-runisle-console"] !== "1") return abort(route);
  if (headers.authorization) {
    if (secondary || !useKey || headers.cookie || headers["x-csrf-token"]) return abort(route);
  } else if (!/\/auth\/(session|login)$/.test(p) && (!headers["x-csrf-token"] || useKey && !secondary)) return abort(route);
  if (method === "GET") {
    if (p === images + "/builds" || secondary && p === images + "/import-options") return abort(route);
    if (!/^\/api\/v1\/(auth\/session|users|me|tenants|projects|events|hosts|operations|sandboxes|workspaces|runtime-providers|image-catalog|vm-images|outbound-policies)(\/|$)/.test(p) ||
        /\/(files|terminal|exec|debug|repositories|sessions|test-runs)(\/|$)/.test(p)) return abort(route);
    return route.continue();
  }
  if (method === "POST" && /^\/api\/v1\/auth\/(login|password|logout)$/.test(p)) return route.continue();
  if (secondary || preview) return abort(route);
  if (roleRun && testUser && method === "PUT" && p === root + "users/" + testUser + "/password" && headers["if-match"] && req.postDataJSON().username === roleName) return route.continue();
  if (method !== "PUT" && !headers["idempotency-key"]) return abort(route);
  // Private small-disk acceptance ends at verification, regardless of its outcome.
  if (pair === "small") {
    if (method === "POST" && p === images + "/imports") {
      const data = req.postDataJSON();
      if (resumePair || owned.size || data.image_id || data.name !== baseName || data.source?.size_bytes !== 2 ** 31) return abort(route);
    } else if (!(method === "PUT" && /^\/api\/v1\/vm-images\/vmimg_[a-zA-Z0-9_-]+\/chunks\/\d+$/.test(p)) &&
        !(method === "POST" && p.endsWith("/complete"))) return abort(route);
  }
  if (roleRun) {
    if (!testUser && method === "POST" && p === root + "users" && req.postDataJSON().name === roleName && req.postDataJSON().role === "viewer") return route.continue();
    if (testUser && method === "PATCH" && p === root + "users/" + testUser + "/membership" && headers["if-match"] && ["viewer", "member"].includes(req.postDataJSON().role)) return route.continue();
    return abort(route);
  }
  if (method === "POST" && p === root + "projects" && !project && req.postDataJSON().name === projectName) return route.continue();
  if (method === "POST" && p === images + "/imports") {
    const data = req.postDataJSON();
    if (pair && p === images + "/imports" && (data.source?.name !== "root.ext4" || (pair === "platform" ? data.kernel !== undefined : data.kernel?.name !== "vmlinux"))) return abort(route);
    if (data.parent_revision_id || data.script || data.packages || data.kernel_revision_id && !owned.has(data.kernel_revision_id)) return abort(route);
    if (!data.name.startsWith("vm-") || !data.name.endsWith(unique)) return abort(route);
    return route.continue();
  }
  if (method === "POST" && (p === images + "/recommend" || p === root + "sandboxes" && !sandbox) &&
      project && req.postDataJSON().project_id === project) return route.continue();
  if (method === "DELETE" && sandbox && p === root + "sandboxes/" + sandbox && headers["if-match"]) return route.continue();
  const [, id, action] = p.match(/^\/api\/v1\/vm-images\/(vmimg_[a-zA-Z0-9_-]+)(?:\/(.+))?$/) ?? [];
  if (!owned.has(id) && creating) await creating;
  if (!owned.has(id)) return abort(route);
  if (method === "PATCH" && !action && headers["if-match"]) return route.continue();
  if (method === "POST" && /^(complete|cancel|retry|publish|disable|rollback|revalidate|revoke)$/.test(action) && headers["if-match"]) return route.continue();
  if (method === "PUT" && /^chunks\/\d+$/.test(action) && /^[a-f0-9]{64}$/.test(headers["x-chunk-sha256"])) {
    const part = url.searchParams.get("part");
    if (pair) {
      if (!["root", "kernel"].includes(part) || url.searchParams.get("progress") !== "compact" ||
          headers["content-type"] !== "application/octet-stream") return abort(route);
    }
    if (pausePart && part === "root" && action === "chunks/1") {
      pausePart = false;
      notifyHeld();
      await releasing;
      return route.abort().catch(() => {});
    }
    assert(!sent.has(req.url()));
    sent.add(req.url());
    return route.continue();
  }
  return abort(route);
}

async function receipt(page, method, pathname, click) {
  const [res] = await Promise.all([
    page.waitForResponse((res) => path(res) === pathname && res.request().method() === method, { timeout: 60000 }), click(),
  ]);
  assert(res.ok());
  return res.json();
}

async function state(page, label, timeout = 180000) {
  await page.locator('main [role=status]').getByText(label, { exact: true }).first().waitFor({ timeout });
  assert(!violation);
}

async function confirm(page, name, endpoint, kind = "POST") {
  await button(page, name).click();
  const result = await receipt(page, kind, endpoint, () => button(dialog(page), name).click());
  await dialog(page).waitFor({ state: "hidden" });
  return result;
}

async function create(page, kind, buttonName) {
  creating = receipt(page, "POST", images + "/" + kind, () => button(dialog(page), buttonName).click());
  const res = await creating;
  assert(res.template_revision_id.startsWith("vmimg_") && res.state === "uploading");
  owned.add(res.template_revision_id);
  creating = undefined;
  return res;
}

async function desktopOrPhone(page) {
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
  if (await dialog(page).isVisible()) assert(await dialog(page).evaluate((el) => el.scrollWidth <= el.clientWidth + 1));
}

async function login(page, password) {
  await input(page, "username").fill("admin");
  await input(page, "current").fill(password);
  await button(page, "登录").click();
}

async function navigateToImage(page, id) {
  assert(owned.has(id));
  const relative = "/image-catalog/" + id + "?view=vm";
  if (!useKey) return page.goto(origin + relative);
  await page.locator('[role=dialog]').waitFor({ state: "detached" });
  await page.locator("header [data-command-trigger]").click();
  await dialog(page).getByRole("combobox").fill("/image-catalog");
  await dialog(page).getByRole("option").filter({ hasText: "镜像目录" }).click();
  await page.locator('main a[href="' + relative + '"]').first().click();
}

async function logout(page) {
  const header = page.locator("header");
  await button(header, "账户菜单").click();
  await page.getByRole("menuitem", { name: "退出登录" }).click();
  await button(page.getByRole("alertdialog"), "退出登录").click();
  await page.getByText("登录控制台", { exact: true }).waitFor();
}

async function verifyRoles(page) {
  mark("temporary-viewer");
  await page.locator('a[href="/users"]').first().click();
  await button(page, "添加成员").click();
  await dialog(page).getByLabel("成员名称").fill(roleName);
  const user = await receipt(page, "POST", root + "users", () => button(dialog(page), "创建成员").click());
  assert(user.name === roleName && user.role === "viewer" && user.user_id);
  testUser = user.user_id;
  const row = page.getByRole("table", { name: "成员列表" }).getByRole("row").filter({ hasText: roleName });
  const temp = randomBytes(24).toString("hex");
  const changed = randomBytes(24).toString("hex");
  let session;
  try {
    await button(row, "设置登录").click();
    await input(dialog(page), "username").fill(roleName);
    await input(dialog(page), "next").fill(temp);
    await input(dialog(page), "confirm").fill(temp);
    await button(dialog(page), "保存登录设置").click();
    await button(row, "重置密码").waitFor();
    session = await browser.newContext({ locale: "zh-CN", serviceWorkers: "block", acceptDownloads: false });
    await session.routeWebSocket("**/*", (ws) => { violation = true; return ws.close(); });
    await session.route("**/*", (route) => guard(route, true).catch(() => abort(route)));
    const visitor = await session.newPage();
    visitor.setDefaultTimeout(10000);
    visitor.on("pageerror", () => { violation = true; });
    await visitor.goto(origin + "/login");
    const enter = async (password) => {
      await input(visitor, "username").fill(roleName);
      await input(visitor, "current").fill(password);
      await button(visitor, "登录").click();
    };
    await enter(temp);
    await visitor.getByText("首次登录，请修改密码", { exact: true }).waitFor();
    await input(visitor, "current").fill(temp);
    await input(visitor, "next").fill(changed);
    await input(visitor, "confirm").fill(changed);
    await button(visitor, "保存新密码").click();
    await visitor.getByText("登录控制台", { exact: true }).waitFor();
    for (const member of [false, true]) {
      if (member) {
        mark("temporary-member");
        await button(row, "修改角色").click();
        await dialog(page).getByRole("combobox").click();
        await page.getByRole("option", { name: "成员", exact: true }).click();
        await button(dialog(page), "保存角色").click();
        await row.getByText("成员", { exact: true }).waitFor();
      }
      await visitor.goto(origin + "/login");
      await receipt(visitor, "POST", root + "auth/login", () => enter(changed));
      await visitor.locator("header [data-command-trigger]").waitFor();
      const list = await receipt(visitor, "GET", images, () => visitor.goto(origin + "/image-catalog?view=vm"));
      assert(list.items.some((v) => v.name === baseName) && list.items.some((v) => v.name === reusedName));
      const link = visitor.getByRole("link", { name: baseName + " · v1", exact: true });
      await link.waitFor();
      await expect(button(visitor, "导入虚拟机镜像")).toHaveCount(0);
      await expect(button(visitor, "按任务匹配镜像")).toHaveCount(Number(member));
      await link.click();
      await state(visitor, "已发布", 12000);
      await expect(button(visitor, "派生构建")).toHaveCount(0);
      for (const name of ["禁用镜像", "编辑属性", "撤销镜像"]) await expect(button(visitor, name)).toHaveCount(0);
      await logout(visitor);
    }
  } finally {
    await session?.close();
    await page.keyboard.press("Escape");
    await dialog(page).waitFor({ state: "hidden" });
    await button(row, "停用成员").click();
    await button(dialog(page), "确认停用成员").click();
    await button(row, "恢复成员").waitFor();
    console.log("temporary account disabled");
  }
}

// Only a blank dialog and hardcoded sample metadata are shown. Never submit a request.
async function previewImport(page, disk) {
  mark("preview-import");
  const directory = lstatSync(screenshots);
  assert(directory.isDirectory() && directory.uid === process.getuid() && (directory.mode & 0o777) === 0o700);
  await page.locator("header [data-command-trigger]").click();
  const panel = dialog(page);
  await panel.getByRole("combobox").fill("/image-catalog");
  await panel.getByRole("option").filter({ hasText: "镜像目录" }).click();
  await button(page, "导入虚拟机镜像").click();
  const mode = panel.getByRole("combobox", { name: "内核来源" });
  async function shot(name, menu = false) {
    await desktopOrPhone(page);
    await expect(panel.locator('input[type=password]')).toHaveCount(0);
    const clip = await page.locator('[data-slot="dialog-content"]').boundingBox();
    assert(clip && clip.width > 0 && clip.height > 0);
    if (menu) {
      const bounds = await page.getByRole("listbox").boundingBox();
      assert(bounds && bounds.y >= clip.y && bounds.y + bounds.height <= clip.y + clip.height);
    }
    await page.locator('[data-slot="dialog-content"]').screenshot({ path: screenshots + "/" + name + ".png", animations: "disabled" });
  }
  await mode.waitFor();
  await panel.evaluate(async (node) => { await Promise.all(node.getAnimations().map((animation) => animation.finished)); });
  await expect(panel.locator("input").first()).toHaveValue("");
  await shot("import-desktop");
  await page.setViewportSize({width:390,height:844});
  await shot("import-mobile");
  await page.setViewportSize({width:1440,height:1640});
  await mode.click();
  await expect(page.getByRole("option")).toHaveCount(3);
  await shot("import-sources", true);
  await page.getByRole("option",{name:"自带内核",exact:true}).click();
  await field(panel, "镜像名称").fill("RunIsle Linux · Python 3.12");
  await field(panel, "根盘文件").setInputFiles(disk);
  await field(panel, "内核文件").setInputFiles(fixture + "/vmlinux");
  await panel.locator("label", { hasText: "我确认此内核来源可信" }).getByRole("checkbox").click();
  await field(panel, "发行版名称").fill("runisle");
  await field(panel, "发行版本").fill("1.0");
  await button(panel, "添加开发语言").click();
  await field(panel, "开发语言").fill("python3");
  await field(panel, "语言版本").fill("3.12.16");
  await field(panel, "用途").fill("Python 数据处理");
  await field(panel, "标签（逗号分隔）").fill("python3, linux");
  await field(panel, "匹配偏好（逗号分隔）").fill("python3");
  await field(panel, "版本说明").fill("RunIsle Linux 1.0 · Python 3.12.16");
  await page.setViewportSize({width:1440,height:2000});
  await panel.evaluate((node) => { node.scrollTop = 0; });
  await expect(button(panel, "上传并验证")).toBeEnabled();
  await shot("import-example");
  await button(panel, "取消").click();
  await panel.waitFor({state:"hidden"});
}

async function verifyRevision(page, disk, reused, base) {
  const reusedPath = images + "/" + reused.template_revision_id;
  mark("platform-revision");
  await button(page, "创建新版本").click();
  const panel = dialog(page);
  await panel.getByRole("combobox", {name:"内核来源"}).click();
  await page.getByRole("option", {name:"平台内核", exact:true}).click();
  await field(panel, "根盘文件").setInputFiles(disk);
  await expect(panel.getByText("144 MiB", {exact:true})).toBeVisible();
  const notes = panel.getByRole("textbox", {name:"版本说明", exact:true});
  await expect(notes).toHaveValue("First release");
  await notes.fill("Second release");
  const version = await create(page, "imports", "上传并验证");
  assert(version.kernel_source === "platform" && !version.kernel_revision_id && !version.kernel);
  assert(version.image_id === reused.image_id && version.revision_number === reused.revision_number + 1);
  await page.waitForURL("**/image-catalog/" + version.template_revision_id + "?view=vm");
  await state(page, "已验证");
  const platform = await confirm(page, "发布镜像", images + "/" + version.template_revision_id + "/publish");
  assert(platform.cold_boots === 2 && platform.release_notes === "Second release");
  await state(page, "已发布");
  mark("rollback");
  await page.getByRole("link", { name: reusedName + " · v1", exact: true }).click();
  const old = await confirm(page, "回退至此版本", reusedPath + "/rollback");
  assert(old.template_revision_id === reused.template_revision_id && old.is_current && old.release_notes === "First release" && old.preferences[0] === unique);
  const current = page.getByRole("link", { name: reusedName + " · v1", exact: true }).locator("..");
  await current.getByText("当前版本", { exact: true }).waitFor();
  if (screenshots) {
    // Leave enough room for the full revision page below the sticky header.
    await page.setViewportSize({ width: 1440, height: 1440 });
    await page.locator("[data-sonner-toast]").first().waitFor({ state: "hidden" });
    await expect.poll(() => page.locator("main").evaluate((el) =>
      el.getBoundingClientRect().top >= document.querySelector("header").getBoundingClientRect().bottom - 1)).toBeTruthy();
    await capture(page.locator("main"), "vm-rollback");
  }
  mark("discard-test-revisions");
  for (const item of (retain ? [version] : [version, reused, base])) {
    const id = item.template_revision_id;
    await navigateToImage(page, id);
    const retired = await confirm(page, "撤销镜像", images + "/" + id + "/revoke");
    assert(retired.state === "revoked");
    await state(page, "已撤销");
  }
}

async function main() {
  assert(!process.env.DEBUG && !process.env.PWDEBUG);
  assert(/^\/tmp\/(?:ri-console-|ri-kernel\.|ri-import\.)[a-zA-Z0-9_-]+\/fixture$/.test(fixture));
  assert(!pair || ["full", "small", "fixture", "clean", "dirty", "identity", "platform"].includes(pair) && !roleRun);
  assert(!resumePair || pair && /^[0-9a-f]{16}$/.test(resumePair));
  assert(pair !== "platform" || !resumePair);
  assert(process.env.TMPDIR?.startsWith("/dev/shm/") && process.env.HOME?.startsWith("/dev/shm/"));
  const dir = lstatSync(fixture);
  assert(dir.isDirectory() && dir.uid === process.getuid() && (dir.mode & 0o777) === 0o700);
  const disk = fixture + "/root.ext4";
  assert(lstatSync(disk).isFile() && lstatSync(disk).size >= 16 * 1024 * 1024);
  const cert = new X509Certificate(readFileSync(fixture + "/server.crt"));
  const pin = createHash("sha256").update(cert.publicKey.export({ type: "spki", format: "der" })).digest("base64");
  browser = await chromium.launch({ headless: true, args: ["--disable-background-networking", "--disable-sync", "--disable-quic",
    "--no-proxy-server", "--disable-breakpad", "--ignore-certificate-errors-spki-list=" + pin, "--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1"] });
  const expectedBrowser = process.env.RUNISLE_UI_TEST_BROWSER_VERSION ?? "151.0.7922.34";
  assert.equal(browser.version(), expectedBrowser);
  console.log("Chromium", browser.version());
  const context = await browser.newContext({ locale: "zh-CN", serviceWorkers: "block", acceptDownloads: false, viewport: { width: 1440, height: 960 } });
  await context.routeWebSocket("**/*", (ws) => { violation = true; return ws.close(); });
  await context.route("**/*", (route) => guard(route).catch(() => abort(route)));
  const page = await context.newPage();
  page.setDefaultTimeout(18000);
  page.on("pageerror", () => { violation = true; });
  page.on("download", () => { violation = true; });
  page.on("response", (res) => {
    if (res.status() >= 400 && !(path(res) === root + "auth/session" && res.status() === 401)) apiErrors.add(res.status());
  });
  console.log("disposable-run", unique);
  mark("fixture-login");
  await page.goto(origin + "/login");
  const initial = privateFile(useKey ? "admin-token" : "password");
  const replacement = randomBytes(24).toString("hex");
  if (useKey) {
    await button(page, "使用 API Key 登录").click();
    await input(page, "key").fill(initial);
    await button(page, "登录").click();
  } else {
    await login(page, initial);
    await page.getByText("首次登录，请修改密码", { exact: true }).waitFor();
    await input(page, "current").fill(initial);
    await input(page, "next").fill(replacement);
    await input(page, "confirm").fill(replacement);
    await button(page, "保存新密码").click();
    await page.getByText("登录控制台", { exact: true }).waitFor();
    await login(page, replacement);
  }
  await page.getByRole("heading", { name: "运行总览" }).waitFor();

  if (finish) {
    assert(!pair && !roleRun && !preview && useKey && retain && /^[0-9a-f]{16}$/.test(finish));
    mark("resume-before-platform-revision");
    await page.locator("header [data-command-trigger]").click();
    await dialog(page).getByRole("combobox").fill("/image-catalog");
    const list = await receipt(page, "GET", images, () => dialog(page).getByRole("option").filter({ hasText: "镜像目录" }).click());
    assert(!list.next_cursor);
    const base = list.items.find((item) => item.name === baseName && item.is_current && item.state === "published");
    const revisions = list.items.filter((item) => item.name === reusedName);
    assert(revisions.length === 1 && base && base.kernel_sha256 === privateFile("kernel.sha256"));
    const reused = revisions[0];
    assert(reused.revision_number === 1 && reused.is_current && reused.state === "published" &&
      reused.kernel_revision_id === base.template_revision_id && reused.preferences[0] === unique);
    await page.getByRole("link", {name: reusedName + " · v1", exact:true}).click();
    await state(page, "已发布");
    owned.add(reused.template_revision_id);
    await verifyRevision(page, disk, reused, base);
    assert(!violation && !apiErrors.size);
    await logout(page);
    await context.close();
    console.log("PASS platform revision, rollback, retirement", unique, sent.size);
    return;
  }
  if (preview) {
    assert(!pair && !roleRun && useKey && screenshots && /^\/tmp\/ri-import\./.test(fixture));
    await previewImport(page, disk);
    await logout(page);
    assert(!violation && !apiErrors.size);
    await context.close();
    console.log("PASS import controls preview");
    return;
  }
  if (roleRun) {
    assert(useKey && /^[0-9a-f]{16}$/.test(roleRun));
    await verifyRoles(page);
    await logout(page);
    assert(!violation && !apiErrors.size);
    await context.close();
    console.log("PASS temporary viewer and member permissions");
    return;
  }

  if (!["fixture", "dirty", "identity", "platform", "small"].includes(pair) && !resumePair) {
    mark("create-empty-project");
    await page.getByRole("link", { name: "项目", exact: true }).first().click();
    await button(page, "新建项目").click();
    await field(dialog(page), "项目名称").fill(projectName);
    const created = await receipt(page, "POST", root + "projects", () => button(dialog(page), "新建项目").click());
    assert(created.name === projectName && created.project_revision_manifest_id);
    project = created.project_id;
    await page.waitForURL(origin + "/projects/" + project);
    await page.getByRole("heading", { name: projectName, exact: true }).waitFor();
    await dialog(page).waitFor({ state: "detached" });
  }
  if (pair) {
    await require("./vm-kernel-https.cjs")({
      page, pair, resumePair, baseName, dialog, field, button, mark, privateFile,
      receipt, state, create, confirm, capture, desktopOrPhone, images, owned, sent,
      startPause: () => { pausePart = true; return held; }, release, disk, useKey,
      reenter: async () => {
        if (useKey) {
          await button(page, "使用 API Key 登录").click();
          await input(page, "key").fill(initial);
          await button(page, "登录").click();
        }
      },
    });
    assert(!violation && !apiErrors.size);
    await logout(page);
    await context.close();
    console.log("PASS kernel pair", pair, unique, "unique chunks", sent.size);
    return;
  }

  mark("legacy-links-and-command");
  if (!useKey) {
    for (const legacy of ["/templates", "/templates/retired"]) {
      await page.goto(origin + legacy);
      await page.waitForURL(origin + "/image-catalog?view=vm");
      await button(page, "导入虚拟机镜像").waitFor();
      await expect(page.locator('a[href^="/templates"]')).toHaveCount(0);
    }
  }
  mark("catalog-and-import");
  await page.locator('[role=dialog]').waitFor({ state: "detached" });
  await page.locator("header [data-command-trigger]").click();
  await dialog(page).getByRole("combobox").fill("/templates");
  await expect(dialog(page).getByRole("option").filter({hasText:/模板构建|派生构建/})).toHaveCount(0);
  await dialog(page).getByRole("combobox").fill("/image-catalog");
  await dialog(page).getByRole("option").filter({ hasText: "镜像目录" }).click();
  await button(page, "导入虚拟机镜像").click();
  await field(dialog(page), "镜像名称").fill(baseName);
  const panel = dialog(page);
  const requirements = panel.getByText("Firecracker · 根盘兼容性与清理要求", { exact: true }).locator("..");
  await expect(requirements).toBeVisible();
  await expect(requirements.locator("span")).toHaveCount(3);
  await expect(panel.locator("details,[aria-expanded=true]")).toHaveCount(0);
  await expect(panel).not.toContainText(/派生|离线包|构建/);
  for (const width of [390, 1440]) {
    await page.setViewportSize({ width, height: width === 390 ? 844 : 960 });
    await desktopOrPhone(page);
    await expect(requirements).toBeInViewport({ ratio: 0.99 });
    await capture(panel, "vm-import-" + width);
  }
  await field(dialog(page), "用途").fill("base");
  await dialog(page).locator('input[type=file]').setInputFiles({ name: "tiny.raw", mimeType: "application/octet-stream", buffer: Buffer.alloc(4) });
  await expect(button(dialog(page), "上传并验证")).toBeDisabled();
  mark("reject-invalid-disk");
  await field(dialog(page), "镜像名称").fill("vm-invalid-" + unique);
  await dialog(page).locator('input[type=file]').setInputFiles({ name: "blank.raw", mimeType: "application/octet-stream", buffer: Buffer.alloc(16 * 1024 * 1024) });
  const invalid = await create(page, "imports", "上传并验证");
  const invalidPath = images + "/" + invalid.template_revision_id;
  await page.waitForURL(origin + "/image-catalog/" + invalid.template_revision_id + "?view=vm");
  await state(page, "失败");
  assert.equal(await button(page, "发布镜像").count(), 0);
  const retried = await confirm(page, "重试任务", invalidPath + "/retry");
  assert(retried.state === "queued");
  await state(page, "失败");
  const cancelled = await confirm(page, "取消任务", invalidPath + "/cancel");
  assert(cancelled.state === "cancelled");
  await state(page, "已取消");

  mark("import-real-root");
  await page.locator('main a[href="/image-catalog?view=vm"]').first().click();
  await button(page, "导入虚拟机镜像").click();
  await field(dialog(page), "镜像名称").fill(baseName);
  await field(dialog(page), "标签（逗号分隔）").fill(sharedTag);
  await dialog(page).locator('input[type=file]').setInputFiles(disk);
  const MiB = 1024 * 1024;
  const kernel = fixture + "/vmlinux";
  const bytes = lstatSync(kernel).size;
  assert(lstatSync(kernel).isFile() && lstatSync(disk).size === 48 * MiB);
  const minimum = field(panel, "最小系统盘");
  const mode = panel.getByRole("combobox", { name: "内核来源" });
  const selectKernel = async (name) => {
    await mode.click();
    await page.getByRole("option", { name, exact: true }).click();
  };
  await expect(mode).toHaveText("平台内核");
  await expect(minimum).toHaveValue("48");
  await expect(panel.getByText("144 MiB", { exact: true })).toBeVisible();
  await minimum.fill("49");
  await expect(button(panel, "上传并验证")).toBeDisabled();
  await expect(panel).toContainText("不超过根盘大小");
  await minimum.fill("32");
  await panel.getByRole("combobox", { name: "容量单位" }).click();
  await page.getByRole("option", { name: "GiB", exact: true }).click();
  await expect(minimum).toHaveValue("0.03125");
  await selectKernel("自带内核");
  await field(panel, "内核文件").setInputFiles(kernel);
  await expect(button(panel, "上传并验证")).toBeDisabled();
  await panel.locator("label", { hasText: "我确认此内核来源可信" }).getByRole("checkbox").click();
  const combined = Number((3 * (48 + bytes / MiB)).toFixed(3)) + " MiB";
  await expect(panel.getByText(combined, { exact: true })).toBeVisible();
  const base = await create(page, "imports", "上传并验证");
  assert(base.kernel_source === "uploaded" && base.min_rootfs_bytes === 32 * MiB);
  await page.waitForURL("**/image-catalog/" + base.template_revision_id + "?view=vm");
  await state(page, "已验证");
  const basePath = images + "/" + base.template_revision_id;
  assert.equal([...sent].filter((url) => new URL(url).pathname.startsWith(basePath + "/chunks/")).length, 12 + Math.ceil(bytes / base.chunk_size));
  mark("publish-uploaded");
  const published = await confirm(page, "发布镜像", basePath + "/publish");
  assert(published.is_current && published.verified_at && published.rootfs_sha256 && published.state === "published");
  assert.equal(published.kernel_sha256, privateFile("kernel.sha256"));
  assert.equal(published.source.sha256, privateFile("root.sha256"));
  assert(published.cold_boots === 2 && published.size_bytes === 48 * MiB);
  await state(page, "已发布");
  await expect(button(page, "派生构建")).toHaveCount(0);

  mark("reuse-declarations");
  await page.locator('main a[href="/image-catalog?view=vm"]').first().click();
  const options = await receipt(page, "GET", images + "/import-options", () => button(page, "导入虚拟机镜像").click());
  assert(options.kernels.some((k) => k.template_revision_id === published.template_revision_id && k.kernel_sha256 === published.kernel_sha256));
  await field(panel, "镜像名称").fill(reusedName);
  await field(panel, "根盘文件").setInputFiles(disk);
  await selectKernel("复用已发布内核");
  await expect(button(panel, "上传并验证")).toBeDisabled();
  await panel.getByRole("combobox", { name: "来源修订" }).click();
  await page.getByRole("option").filter({hasText:baseName}).click();
  await expect(panel).toContainText(published.kernel_sha256);
  await expect(panel.getByText(combined, { exact: true })).toBeVisible();
  await field(panel, "标签（逗号分隔）").fill(sharedTag);
  await field(panel, "匹配偏好（逗号分隔）").fill("original");
  await field(panel, "发行版本").fill("1.0");
  await expect(button(panel, "上传并验证")).toBeDisabled();
  await field(panel, "发行版名称").fill("runisle");
  await field(panel, "版本说明").fill("First release");
  for (const [name, version] of [["python3", "3.12.16"], ["python3", "3.10"], ["unknownlang", "7"]]) {
    await button(panel, "添加开发语言").click();
    await field(panel, "开发语言").last().fill(name);
    await field(panel, "语言版本").last().fill(version);
  }
  await button(panel, "添加开发语言").click();
  await expect(button(panel, "上传并验证")).toBeDisabled();
  await button(panel, "移除语言 4").click();
  await page.setViewportSize({width: 390, height:844});
  await desktopOrPhone(page);
  await page.setViewportSize({width: 1440, height:2048});
  await panel.evaluate((node) => { node.scrollTop = 0; });
  await capture(panel, "vm-reuse");
  await page.setViewportSize({width: 1440, height:960});
  pausePart = true;
  const reused = await create(page, "imports", "上传并验证");
  assert(reused.kind === "base" && reused.kernel_source === "reused" && !reused.kernel &&
    reused.kernel_revision_id === base.template_revision_id && reused.min_rootfs_bytes === 48 * MiB);
  await Promise.race([held, page.waitForTimeout(20000).then(() => { throw Error("missing-block"); })]);
  mark("pause-and-resume");
  await button(dialog(page), "暂停上传").click();
  release();
  await button(dialog(page), "查看修订").click();
  await page.waitForURL(origin + "/image-catalog/" + reused.template_revision_id + "?view=vm");
  if (!useKey) await page.reload();
  await button(page, "继续上传").click();
  await expect(panel.getByRole("combobox", { name: "内核来源" })).toBeDisabled();
  await expect(panel).toContainText("已锁定来源");
  await expect(panel.locator('input[type=file]')).toHaveCount(1);
  await dialog(page).locator('input[type=file]').setInputFiles(disk);
  // Substitute a same-size disk locally. The browser must reject it before sending more bytes.
  const count = sent.size;
  await dialog(page).locator('input[type=file]').evaluate(async (input) => {
    const original = input.files[0];
    const first = new Uint8Array(await original.slice(0, 1).arrayBuffer());
    first[0] ^= 1;
    const data = new DataTransfer();
    data.items.add(new File([first, original.slice(1)], "changed.ext4"));
    input.files = data.files;
    input.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await button(dialog(page), "继续上传").click();
  await dialog(page).getByText("DIGEST_MISMATCH", { exact: true }).waitFor();
  assert.equal(sent.size, count);
  await dialog(page).locator('input[type=file]').setInputFiles(disk);
  await button(dialog(page), "继续上传").click();
  await dialog(page).waitFor({ state: "hidden", timeout: 120000 });
  await state(page, "已验证");
  const reusedPath = images + "/" + reused.template_revision_id;
  const requests = [...sent].filter((url) => new URL(url).pathname.startsWith(reusedPath + "/chunks/"));
  assert(requests.length === 12 && requests.every((url) => new URL(url).searchParams.get("part") === "root"));
  const verified = await receipt(page, "GET", reusedPath, () => button(page, "刷新").click());
  assert(verified.kernel_sha256 === published.kernel_sha256 && verified.cold_boots === 2 && verified.source.sha256 === published.source.sha256);
  for (const badge of ["与实测一致", "与实测冲突", "未实测"]) await page.getByText(badge, {exact:true}).first().waitFor();
  await capture(page.getByText("匹配属性", { exact: true }).locator('xpath=ancestor::*[@data-slot="card"][1]'), "vm-declarations");
  mark("edit-attributes");
  await button(page, "编辑属性").click();
  await field(dialog(page), "用途").fill(unique);
  await field(panel, "匹配偏好（逗号分隔）").fill(unique);
  const edited = await receipt(page, "PATCH", reusedPath, () => button(dialog(page), "保存属性").click());
  assert(edited.purpose === unique && edited.tags.includes(sharedTag) && edited.rootfs_sha256 === verified.rootfs_sha256 && edited.preferences[0] === unique && edited.declared_languages.length === 3);
  await dialog(page).waitFor({ state: "hidden" });
  if (!useKey) await page.reload();
  await page.getByText(unique, { exact: true }).first().waitFor();
  mark("mobile-theme");
  await page.setViewportSize({ width: 390, height: 844 });
  const header = page.locator("header");
  await button(header, "切换主题").click();
  await page.getByRole("menuitem", { name: "深色" }).click();
  await button(header, "切换至英文").click();
  await button(page, "Edit attributes").click();
  await desktopOrPhone(page);
  await capture(dialog(page), "vm-attributes-dark-mobile");
  await page.keyboard.press("Escape");
  await dialog(page).waitFor({ state: "hidden" });
  await button(header, "Switch to Chinese").click();
  await page.setViewportSize({ width: 1440, height: 960 });

  let publishedAt;
  page.on("response", (res) => {
    if (path(res) === reusedPath + "/publish" && res.ok()) publishedAt = Date.now();
  });
  const released = await confirm(page, "发布镜像", reusedPath + "/publish");
  assert(released.is_current && released.state === "published");
  await state(page, "已发布");

  mark("task-match");
  await page.locator('main a[href="/image-catalog?view=vm"]').first().click();
  const search = page.getByRole("searchbox", { name: "搜索镜像" });
  await search.fill("runisle unknownlang 7");
  await expect(page.getByRole("link", { name: reusedName + " · v1", exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: baseName + " · v1", exact: true })).toHaveCount(0);
  await search.fill("");
  await button(page, "按任务匹配镜像").click();
  await field(dialog(page), "沙箱名称").fill("vm-sandbox-" + unique);
  await dialog(page).getByRole("combobox").first().click();
  await page.getByRole("option", { name: projectName, exact: true }).click();
  await field(dialog(page), "任务描述").fill(sharedTag);
  const firstRequest = page.waitForRequest((req) => path(req) === images + "/recommend" && req.method() === "POST")
    .then(() => Date.now() - publishedAt);
  const tie = await receipt(page, "POST", images + "/recommend", () => button(dialog(page), "匹配镜像").click());
  console.log("publish-to-first-match-ms", await firstRequest);
  assert(tie.status === "needs_selection" && tie.candidates.length >= 2 && !tie.plan_id);
  assert.deepEqual(new Set(tie.candidates.slice(0, 2).map((item) => item.template_revision_id)),
    new Set([base.template_revision_id, reused.template_revision_id]));
  await expect(button(dialog(page), "使用计划创建沙箱")).toBeDisabled();
  const manual = await receipt(page, "POST", images + "/recommend", () =>
    button(dialog(page).getByText(reused.template_revision_id, { exact: true }).locator(".."), "选择此修订").click());
  assert(manual.status === "resolved" && manual.template_revision_id === reused.template_revision_id);
  await dialog(page).getByText(manual.plan_id, { exact: true }).waitFor();
  await dialog(page).getByRole("textbox", { name: "任务描述" }).fill(unique);
  await field(dialog(page), "匹配偏好（逗号分隔）").fill(unique);
  await expect(button(dialog(page), "使用计划创建沙箱")).toBeDisabled();
  mark("observed-requirements");
  await field(panel, "发行版名称").fill("runisle");
  await field(panel, "发行版本").fill("1.0");
  await minimum.fill("49");
  const impossible = await receipt(page, "POST", images + "/recommend", () => button(panel, "匹配镜像").click());
  assert(!impossible.plan_id && !impossible.candidates?.length);
  await minimum.fill("48");
  await button(panel, "添加工具要求").click();
  await field(panel, "工具名称").fill("python3");
  await field(panel, "版本要求").fill("3.10");
  const mismatch = await receipt(page, "POST", images + "/recommend", () => button(panel, "匹配镜像").click());
  assert(!mismatch.plan_id && !mismatch.candidates?.length);
  await field(panel, "版本要求").fill("3.12.16");
  const match = await receipt(page, "POST", images + "/recommend", () => button(dialog(page), "匹配镜像").click());
  assert(match.candidates[0].size_bytes === 48 * MiB && match.candidates[0].distribution === "runisle" && match.candidates[0].distribution_version === "1.0");
  assert(match.candidates[0].template_revision_id === reused.template_revision_id && match.candidates[0].score === 6);
  assert(match.status === "resolved" && match.plan_id && match.template_revision_id === reused.template_revision_id);
  await dialog(page).getByText(match.plan_id, { exact: true }).waitFor();
  await capture(dialog(page).locator('[role="status"]').last(), "vm-match");
  mark("sandbox-from-plan");
  const op = await receipt(page, "POST", root + "sandboxes", () => button(dialog(page), "使用计划创建沙箱").click());
  sandbox = op.resource_id;
  assert(sandbox?.startsWith("sandbox_"));
  await page.waitForURL(origin + "/sandboxes/" + sandbox);
  await page.getByText(reused.template_revision_id, { exact: true }).first().waitFor();
  await page.getByText("平台状态", { exact: true }).locator("..").locator('[title="RUNNING"]').waitFor({ timeout: 120000 });
  const live = await receipt(page, "GET", root + "sandboxes/" + sandbox, () => button(page, "刷新").click());
  assert(live.state === "RUNNING" && live.project_id === project && live.template_revision_id === reused.template_revision_id);
  mark("release-owned-sandbox");
  const removal = await confirm(page, "删除沙箱", root + "sandboxes/" + sandbox, "DELETE");
  assert(removal.operation_id);
  if (useKey) await page.locator('main a[href="/operations/' + removal.operation_id + '"]').first().click();
  else await page.goto(origin + "/operations/" + removal.operation_id);
  await page.locator('main [title="succeeded"]').waitFor({ timeout: 120000 });

  mark("disable-and-revalidate");
  await navigateToImage(page, reused.template_revision_id);
  const disabled = await confirm(page, "禁用镜像", reusedPath + "/disable");
  assert(disabled.state === "disabled");
  await state(page, "已禁用");
  await confirm(page, "重新验证", reusedPath + "/revalidate");
  await state(page, "已验证");
  await confirm(page, "发布镜像", reusedPath + "/publish");
  await state(page, "已发布");
  await verifyRevision(page, disk, reused, base);
  assert(!violation && !apiErrors.size);
  assert(await page.evaluate((values) => {
    const saved = JSON.stringify([localStorage, sessionStorage, document.cookie, location.href]);
    return !values.some((v) => saved.includes(v));
  }, [initial, replacement]));
  mark("logout");
  await logout(page);
  if (retain) console.log("MCP-fixture-suffix", unique);
  await context.close();
  console.log("PASS vm-images-https", owned.size, "owned revisions;", sent.size, "verified chunk requests");
}

main().catch((err) => {
  const line = String(err.stack).match(/vm-(?:images|kernel)-https\.cjs:\d+/)?.[0];
  console.error("FAIL", stage, err.name, "test line", line, "http-statuses", [...apiErrors], "policy-or-page-error", violation);
  process.exitCode = 1;
}).finally(async () => { release(); await browser?.close(); });
