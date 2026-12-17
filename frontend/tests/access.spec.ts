import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("manage membership and issue, revoke and replay API keys", async ({ page, request }) => {
  const file = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  if (!file) throw new Error("Use a dedicated console tenant.");
  const token: string = JSON.parse(await readFile(file, "utf8")).token;
  const headers = { Authorization: "Bearer " + token };
  const name = "Test editor " + randomUUID();
  const keyName = "Dedicated " + randomUUID();
  const root = "/api/v1";
  const dialog = page.getByRole("dialog");
  const login = async (credential: string) => {
    await page.getByLabel("API Key").fill(credential);
    await page.getByRole("button", { name: "登录", exact: true }).click();
  };
  const auth = (credential: string) => ({ headers: { Authorization: "Bearer " + credential } });
  const userRow = page.getByRole("list", { name: "成员列表" }).getByRole("listitem").filter({ hasText: name });
  const keyRow = page.getByRole("list", { name: "密钥列表" }).getByRole("listitem").filter({ hasText: keyName });

  await page.goto("/tenants");
  await login(token);
  await page.getByRole("navigation", { name: "租户管理" }).getByRole("link", { name: "成员与角色" }).click();
  await page.getByRole("button", { name: "添加成员" }).click();
  await dialog.getByLabel("成员名称").fill(name);
  await dialog.getByLabel("租户角色").selectOption("member");
  const create = page.waitForResponse((r) => r.url().endsWith(root + "/users") && r.request().method() === "POST");
  await dialog.getByRole("button", { name: "创建成员" }).click();
  const member = await (await create).json();
  const memberURL = root + "/users/" + member.user_id;
  await expect(userRow).toContainText("成员");
  await userRow.getByRole("button", { name: "修改角色" }).click();
  await dialog.getByLabel("租户角色").selectOption("viewer");
  const updated = await request.patch(memberURL + "/membership", {
    headers: { ...headers, "Idempotency-Key": randomUUID(), "If-Match": JSON.stringify(String(member.version)) },
    data: { role: "member" },
  });
  expect(updated.status()).toBe(200);
  await dialog.getByRole("button", { name: "保存角色" }).click();
  await expect(dialog.getByRole("alert")).toContainText("STALE_VERSION");
  await dialog.getByRole("button", { name: "刷新版本" }).click();
  await dialog.getByRole("button", { name: "保存角色" }).click();
  await expect(userRow).toContainText("查看者");
  expect((await (await request.get(memberURL, { headers })).json()).role).toBe("viewer");
  await page.setViewportSize({ width: 390, height: 844 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  await userRow.getByRole("link", { name: "管理密钥" }).click();
  await expect(page.getByText("尚未签发密钥。")).toBeVisible();

  const fillIssue = async (title: string) => {
    await page.getByRole("button", { name: "签发密钥", exact: true }).click();
    await dialog.getByLabel("密钥名称").fill(title);
    const expiry = new Date(Date.now() + 5 * 60_000);
    const local = new Date(expiry.valueOf() - expiry.getTimezoneOffset() * 60_000).toISOString().slice(0, 19);
    await dialog.getByLabel("到期时间（本地时间）").fill(local);
    await dialog.getByRole("button", { name: "签发 API 密钥" }).click();
  };
  await fillIssue(keyName);
  const secret = dialog.getByLabel("一次性显示的密钥");
  await expect(secret).toHaveAttribute("type", "password");
  await dialog.getByRole("button", { name: "显示完整密钥" }).click();
  await expect(secret).toHaveAttribute("type", "text");
  const viewer = await secret.inputValue();
  await dialog.getByRole("button", { name: "关闭回执" }).click();
  await expect(secret).toHaveCount(0);
  await expect(keyRow).toContainText("可用");
  expect((await request.get(root + "/me", auth(viewer))).status()).toBe(200);
  expect((await request.get(root + "/api-keys", auth(viewer))).status()).toBe(403);
  const records = await request.get(root + "/api-keys?user_id=" + member.user_id, { headers });
  expect((await records.text()).includes(viewer)).toBe(false);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  expect(await page.evaluate((value) => JSON.stringify(localStorage).includes(value) ||
    JSON.stringify(sessionStorage).includes(value) || document.documentElement.innerHTML.includes(value), viewer)).toBe(false);
  await keyRow.getByRole("button", { name: "撤销密钥" }).click();
  await dialog.getByRole("button", { name: "确认撤销密钥" }).click();
  await expect(keyRow).toContainText("已撤销");
  expect((await request.get(root + "/me", auth(viewer))).status()).toBe(401);

  let originalKey = "";
  await page.route("**/api/v1/api-keys", async (route) => {
    if (route.request().method() !== "POST") return route.continue();
    const requestKey = route.request().headers()["idempotency-key"];
    if (!originalKey) {
      originalKey = requestKey;
      const result = await route.fetch();
      expect(result.status()).toBe(201);
      return route.abort("failed");
    }
    expect(requestKey === originalKey).toBe(true);
    await route.continue();
  });
  await fillIssue("Lost receipt");
  await expect(dialog.getByRole("alert")).toBeVisible();
  await dialog.getByRole("button", { name: "签发 API 密钥" }).click();
  await expect(dialog).toContainText("无法再次读取密钥");
  await expect(secret).toHaveCount(0);
  await dialog.getByRole("button", { name: "关闭回执" }).click();
  const filteredKeys = async () => (await (await request.get(root + "/api-keys?user_id=" + member.user_id, { headers })).json()).items;
  expect((await filteredKeys()).length).toBe(2);
  await page.getByRole("link", { name: "从成员列表签发密钥" }).click();
  await userRow.getByRole("button", { name: "停用成员" }).click();
  await dialog.getByRole("button", { name: "确认停用成员" }).click();
  await expect(userRow).toContainText("已撤销");
  await userRow.getByRole("button", { name: "恢复成员" }).click();
  await dialog.getByRole("button", { name: "确认恢复成员" }).click();
  await expect(userRow).toContainText("可用");
  expect((await filteredKeys()).every((key: { state: string }) => key.state === "revoked")).toBe(true);
  await userRow.getByRole("link", { name: "管理密钥" }).click();
  await page.getByRole("link", { name: "查看审计日志" }).click();
  await expect(page.getByRole("table", { name: "审计记录" })).toContainText("key.revoke");
  await expect(page.getByRole("table", { name: "审计记录" })).toContainText("user.role");
  await page.goto("/api-keys");
  await login(token);
  const active = page.getByRole("list", { name: "密钥列表" }).getByRole("listitem").filter({ hasText: "本次登录" });
  await expect(active).toBeVisible();
  await expect(active.getByRole("button", { name: "撤销密钥" })).toHaveCount(0);
});

test("dismiss the one-time receipt when another administrator removes access", async ({ page, request }) => {
  const file = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  if (!file) throw new Error("Use a dedicated console tenant.");
  const original = JSON.parse(await readFile(file, "utf8")).token;
  const auth = () => ({ Authorization: "Bearer " + original, "Idempotency-Key": randomUUID() });
  const root = "/api/v1";
  const added = await request.post(root + "/users", { headers: auth(), data: { name: randomUUID(), role: "admin" } });
  expect(added.status()).toBe(201);
  const user = await added.json();
  const issued = await request.post(root + "/api-keys", { headers: auth(), data: {
    user_id: user.user_id, name: randomUUID(), expires_at: new Date(Date.now() + 120_000).toISOString(),
  } });
  expect(issued.status()).toBe(201);
  const update = async (role: string, version: number) => {
    const res = await request.patch(root + "/users/" + user.user_id + "/membership", {
      headers: { ...auth(), "If-Match": JSON.stringify(String(version)) }, data: { role },
    });
    expect(res.status()).toBe(200);
    return (await res.json()).version;
  };

  await page.goto("/api-keys?user_id=" + user.user_id);
  await page.getByLabel("API Key").fill((await issued.json()).token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await page.getByRole("button", { name: "签发密钥", exact: true }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("密钥名称").fill(randomUUID());
  const expiry = new Date(Date.now() + 120_000);
  await dialog.getByLabel("到期时间（本地时间）").fill(new Date(expiry.getTime() - expiry.getTimezoneOffset() * 60_000).toISOString().slice(0, 19));
  await dialog.getByRole("button", { name: "签发 API 密钥" }).click();
  const receipt = dialog.getByLabel("一次性显示的密钥");
  await expect(receipt).toBeVisible();
  const next = await update("viewer", user.version);
  await expect(page.getByRole("alert")).toContainText("FORBIDDEN", { timeout: 18_000 });
  await expect(receipt).toHaveCount(0);
  await update("admin", next);
  await page.getByRole("button", { name: "重试" }).click();
  await expect(page.getByRole("button", { name: "签发密钥", exact: true })).toBeVisible();
  await expect(receipt).toHaveCount(0);
});
