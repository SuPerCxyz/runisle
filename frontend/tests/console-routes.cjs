// Only disposable, seeded data. No network outside the loopback fixture.
const assert = require("node:assert/strict");
const { expect } = require("@playwright/test");
const origin = "https://127.0.0.1:18971";
const button = (page, name) => page.getByRole("button", { name, exact: true });
const desktop = { width: 1440, height: 940 };
const mobile = { width: 390, height: 844 };

async function theme(page, value) {
  await button(page, "切换主题").click();
  await page.getByRole("menuitem", { name: value }).click();
  await expect(page.locator("html")).toHaveClass(value === "深色" ? /\bdark\b/ : /^(?!.*\bdark\b)/);
}

async function account(page, action, english = false) {
  await button(page.locator("header"), english ? "Account menu" : "账户菜单").click();
  await page.getByRole("menuitem", { name: action, exact: true }).click();
}

async function signOut(page, english = false) {
  const action = english ? "Sign out" : "退出登录";
  await account(page, action, english);
  await button(page.getByRole("alertdialog"), action).click();
}

async function capture(page, name, secrets) {
  const output = process.env.RUNISLE_UI_PUBLIC_SCREENSHOTS;
  if (!output) return;
  // Skip all account details. Never capture a filled credential control or auth response.
  const body = await page.locator("body").innerText();
  assert(!secrets.some((secret) => body.includes(secret)));
  assert(!/runisle_[a-zA-Z0-9_-]{24,}|__Host-runisle_session/.test(body));
  assert(!(await page.locator("input").evaluateAll(nodes =>
    nodes.some(n => ["password", "email"].includes(n.type) && n.value !== ""))));
  await page.evaluate(() => document.fonts.ready);
  await page.screenshot({
    path: output + "/" + name + ".png", animations: "disabled",
    mask: [page.locator('[data-sidebar="footer"] [data-sidebar="menu-button"], [aria-label="账户菜单"], [aria-label="Account menu"]')],
    maskColor: "#64748b",
    // Mask within the table stacking context to avoid obscuring the open modal.
    style: 'table[aria-label="成员列表"] tbody td:first-child > * { visibility: hidden !important }',
  });
}

async function navigation(page) {
  const sidebar = page.locator('[data-slot="sidebar"][data-state]');
  const gap = page.locator('[data-slot="sidebar-gap"]');
  await expect(sidebar).toHaveAttribute("data-state", "expanded");
  await expect(sidebar.locator('a[href="/overview"]')).toHaveAttribute("aria-current", "page");
  await expect(gap).toHaveCSS("transition-duration", "0.2s");
  const width = await gap.evaluate(el => el.offsetWidth);
  await page.keyboard.press("Control+b");
  await expect(sidebar).toHaveAttribute("data-state", "collapsed");
  await expect.poll(() => gap.evaluate(el => el.offsetWidth)).toBeLessThan(width);
  await page.keyboard.press("Control+b");
  await expect.poll(() => gap.evaluate(el => el.offsetWidth)).toBe(width);
  const storage = button(sidebar, "存储");
  await storage.click();
  await expect(sidebar.locator('a[href="/volumes"]')).toBeVisible();
  await storage.click();
  await expect(sidebar.locator('a[href="/volumes"]')).toBeHidden();
  const settings = button(page, "打开外观设置");
  await settings.click();
  await expect(page.getByRole("dialog")).toBeVisible();
  await button(page, "第三方许可").click();
  await expect(page.getByRole("dialog").locator("pre")).toContainText("Copyright (c) 2024 Sat Naing");
  await page.keyboard.press("Escape");
  await expect(settings).toBeFocused();
  await page.keyboard.press("Control+k");
  const search = page.getByRole("dialog").getByRole("combobox");
  await expect(search).toBeFocused();
  await search.fill("/projects");
  await expect(page.getByRole("option", { name: /项目/ })).toBeVisible();
  await search.press("Enter");
  await expect(page).toHaveURL(origin + "/projects");
  await expect(sidebar.locator('a[href="/projects"]')).toHaveAttribute("aria-current", "page");
  await page.emulateMedia({ reducedMotion: "reduce" });
  await expect.poll(() => gap.evaluate(el => parseFloat(getComputedStyle(el).transitionDuration))).toBeLessThan(0.002);
  await page.emulateMedia({ reducedMotion: "no-preference" });
}

async function outage(page) {
  // Hold a real request, then disconnect this resource only. Retry goes to the same live API.
  const target = /\/api\/v1\/projects(?:\?.*)?$/;
  let resume, seen;
  const held = new Promise(resolve => { resume = resolve; });
  const started = new Promise(resolve => { seen = resolve; });
  const offline = async route => { seen(); await held; await route.abort("failed"); };
  await page.route(target, offline);
  try {
    await page.goto(origin + "/projects");
    await page.getByText("正在读取数据", { exact: true }).first().waitFor();
    await started;
    resume();
    await page.locator("#console-content").getByRole("alert").first().waitFor();
  } finally {
    resume();
    await page.unroute(target, offline);
  }
  await button(page.locator("#console-content"), "重试").first().click();
  const main = page.locator("#console-content");
  const project = main.getByRole("link", { name: "Release validation" });
  await project.waitFor();
  await page.route(target, offline);
  try {
    await main.getByText("数据已过期", { exact: true }).waitFor({ timeout: 12000 });
    await expect(project).toBeVisible();
  } finally {
    await page.unroute(target, offline);
  }
  await button(main, "重试").first().click();
  await expect(main.getByRole("alert")).toHaveCount(0);
  await main.getByLabel("按名称筛选").fill("not-listed");
  await button(main, "搜索").click();
  await expect(project).toHaveCount(0);
  await main.getByLabel("按名称筛选").fill("Release validation");
  await button(main, "搜索").click();
  await expect(project).toBeVisible();
}

function paths(ids) {
  const project = "/projects/" + ids.project;
  return [
    "/overview", "/projects", project, project + "/deletion", project + "/environments",
    project + "/environment-history", "/tenants", "/users", "/api-keys", "/settings", "/audit",
    "/runtime-providers", "/hosts", "/volumes", "/hosts/missing-host", "/snapshots",
    "/browser-providers", "/mcp-console", "/templates", "/templates/retired", "/image-catalog",
    "/image-catalog/" + ids.image, "/environment-profiles", "/environment-profiles/" + ids.profile,
    "/sandboxes", "/lifecycle", "/network-policies", "/sandboxes/" + ids.sandbox, "/operations", "/operations/" + ids.operation,
  ];
}

async function routes(page, ids, check, verify, secrets) {
  const entries = paths(ids);
  assert.equal(new Set(entries).size, 30); // Login is exercised before and after these routes.
  for (const viewport of [desktop, mobile]) {
    await page.setViewportSize(viewport);
    if (viewport === mobile) {
      await theme(page, "深色");
      await button(page, "切换至英文").click();
      await button(page, "Switch to Chinese").waitFor();
    }
    for (const [index, path] of entries.entries()) {
      check("route-" + (index + 2) + "-" + viewport.width);
      let response;
      if (path === "/environment-profiles/" + ids.profile) {
        const main = page.locator("#console-content");
        await main.locator('a[href="' + path + '"]').click();
        await expect(page).toHaveURL(origin + path);
        await expect(main.getByRole("heading").first()).toBeVisible();
        const status = await page.evaluate(async () => (await fetch(location.href, { method: "HEAD" })).status);
        assert.equal(status, 200);
        response = await page.reload({ waitUntil: "networkidle" });
      } else {
        response = await page.goto(origin + path, { waitUntil: "networkidle" });
      }
      assert.equal(response.status(), 200);
      await expect(page).toHaveURL(origin + (path.startsWith("/templates") ? "/image-catalog?view=vm" : path));
      const main = page.locator("#console-content");
      await expect(main).toBeVisible();
      if (path === "/hosts/missing-host") {
        await expect(main.getByRole("alert")).toBeVisible();
      } else {
        await expect(main.getByRole("heading").first()).toBeVisible();
        await expect(main.getByRole("alert")).toHaveCount(0);
      }
      await expect(main.locator('[aria-busy=true]')).toHaveCount(0);
      await expect(page.locator("html")).toHaveAttribute("lang", viewport === mobile ? /en/ : /zh/);
      assert.equal(await page.locator("html.dark").count(), Number(viewport === mobile));
      await verify(page);
      if (viewport === desktop && [1, 2].includes(index)) await capture(page, index === 1 ? "projects" : "project-detail", secrets);
    }
    if (viewport === mobile) {
      await button(page, "Toggle navigation").click();
      await expect(page.getByRole("dialog").locator('a[href="/operations"]')).toBeVisible();
      await capture(page, "navigation-mobile", secrets);
      await page.keyboard.press("Escape");
      await expect(page.getByRole("dialog")).toBeHidden();
      await button(page, "Switch to Chinese").click();
      await theme(page, "浅色");
    }
  }
  await page.setViewportSize(desktop);
}

async function recovery(page, ids) {
  await page.goto(origin + "/projects/" + ids.project);
  const select = page.getByRole("combobox", { name: /关联副本/ });
  await select.click();
  await page.getByRole("option", { name: /^Source/ }).click();
  const trigger = button(page, "从检查点恢复");
  await trigger.click();
  await page.keyboard.press("Escape");
  await expect(trigger).toBeFocused();
  await trigger.click();
  const modal = page.getByRole("dialog");
  await modal.getByLabel("新副本名称").fill("Recovered");
  const response = page.waitForResponse(res => res.url().endsWith("/restore") && res.request().method() === "POST");
  await button(modal, "恢复为新副本").click();
  const receipt = await response;
  assert.equal(receipt.status(), 201);
  const copy = await receipt.json();
  assert.equal(copy.durability, "saved_local");
  await page.getByText(/已恢复.*Recovered/).waitFor();
  await page.reload();
  await select.click();
  await expect(page.getByRole("option", { name: /^Recovered/ })).toContainText(copy.workspace_id);
  await expect(page.getByRole("option", { name: /^Source/ })).toBeVisible();
  await page.keyboard.press("Escape");
}

module.exports = { account, capture, navigation, outage, recovery, routes, signOut, theme };
