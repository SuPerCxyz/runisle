import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test, type Page } from "@playwright/test";

test("grant project viewer, edit and revoke while the other session remains open", async ({ page, browser, request }) => {
  const file = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  if (!file) throw new Error("Use scripts/test-console.sh with a temporary tenant");
  const token: string = JSON.parse(await readFile(file, "utf8")).token;
  const post = async (route: string, data: object) => {
    const response = await request.post("/api/v1" + route, {
      headers: { Authorization: "Bearer " + token, "Idempotency-Key": randomUUID() }, data,
    });
    expect(response.status(), route).toBe(201);
    return response.json();
  };
  const login = async (context: Page, path: string, auth: string) => {
    await context.goto(path);
    await context.getByLabel("API Key").fill(auth);
    await context.getByRole("button", { name: "登录", exact: true }).click();
  };
  const { user_id: userID } = await post("/users", { role: "member", name: "Isolated member" });
  const { token: member } = await post("/api-keys", { user_id: userID, name: "Membership test", expires_at: new Date(Date.now() + 600000).toISOString() });
  const name = "Authorization " + randomUUID();
  const { project_id: projectID } = await post("/projects", { name });
  const path = "/projects/" + projectID;
  const check = async (status: number, write?: boolean) => {
    const response = await request.get("/api/v1" + path + "/access", { headers: { Authorization: "Bearer " + member } });
    expect(response.status()).toBe(status);
    if (write !== undefined) expect(await response.json()).toMatchObject({ can_manage: false, can_write: write, items: [] });
  };
  const submit = async (title: string) => {
    const box = page.getByRole("dialog", { name: title });
    await box.getByRole("button", { name: title, exact: true }).click();
    await expect(box).toBeHidden();
  };
  await check(404);
  await page.setViewportSize({ width: 390, height: 844 });
  await login(page, path, token);
  await page.getByRole("button", { name: "授权成员" }).click();
  await page.getByRole("dialog").getByLabel("成员 ID").fill(userID);
  await submit("设置项目权限");
  await check(200, false);
  const row = page.getByRole("listitem").filter({ hasText: userID });
  await expect(row).toContainText("只读");
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBeTruthy();
  const client = await browser.newPage({ baseURL: process.env.RUNISLE_UI_TEST_URL, viewport: { width: 390, height: 844 } });
  try {
    await login(client, path, member);
    const edit = client.getByRole("button", { name: "重命名", exact: true });
    await expect(client.getByText("项目访问权限", { exact: true })).toBeVisible();
    await expect(client.getByRole("button", { name: "授权成员" })).toHaveCount(0);
    await expect(edit).toHaveCount(0);
    await row.getByRole("button", { name: "允许编辑" }).click();
    await submit("更改项目权限");
    await check(200, true);
    await expect(edit).toBeVisible({ timeout: 12_000 });
    await client.getByRole("link", { name: "测试目标", exact: true }).click();
    const create = client.getByRole("button", { name: "新建测试目标" });
    await expect(create).toBeVisible();
    await row.getByRole("button", { name: "改为只读" }).click();
    await submit("更改项目权限");
    await check(200, false);
    await expect(create).toHaveCount(0, { timeout: 12_000 });
    await row.getByRole("button", { name: "移除授权" }).click();
    await submit("移除项目授权");
    await expect(row).toHaveCount(0);
    await check(404);
    await expect(client.getByText("该资源不可访问。").first()).toBeVisible({ timeout: 12_000 });
    await expect(client.getByText(name, { exact: true })).toHaveCount(0);
  } finally {
    await client.close();
  }
});
