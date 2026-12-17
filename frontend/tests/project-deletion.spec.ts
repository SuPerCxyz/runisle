import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("review retention, issue and revoke a grant, then cancel a scheduled project deletion", async ({ page, request }) => {
  const file = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  if (!file) throw new Error("Use scripts/test-console.sh for an isolated tenant.");
  const { token }: { token: string } = JSON.parse(await readFile(file, "utf8"));
  const headers = { Authorization: "Bearer " + token };
  const name = "保留测试 " + randomUUID().slice(0, 8);
  const response = await request.post("/api/v1/projects", { headers: { ...headers, "Idempotency-Key": randomUUID() }, data: { name } });
  expect(response.status()).toBe(201);
  const project = await response.json();
  const path = "/projects/" + project.project_id;
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));
  async function preview() {
    const result = await request.get("/api/v1" + path + "/deletion", { headers });
    expect(result.status()).toBe(200);
    return await result.json();
  }
  async function action(trigger: string, title = trigger) {
    await page.getByRole("button", { name: trigger, exact: true }).click();
    const dialog = page.getByRole("dialog", { name: title });
    await expect(dialog).toBeVisible();
    if (trigger === "批准删除" || trigger === "安排删除") {
      await expect(dialog).toContainText(name);
      await expect(dialog).toContainText("本次保留 14 天");
      await expect(dialog).toContainText("凭据自然到期");
      await expect(dialog).toContainText("UTC");
    }
    await dialog.getByRole("button", { name: title, exact: true }).click();
    await expect(dialog).toBeHidden();
  }
  await page.goto(path);
  await page.getByLabel("API Key").fill(token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page.getByRole("heading", { name })).toBeVisible();
  await action("归档", "归档项目");
  await expect(page.getByText("成功", { exact: true })).toBeVisible();
  await page.getByRole("link", { name: "项目", exact: true }).click();
  await page.getByRole("link", { name, exact: true }).click();
  await page.getByRole("link", { name: "项目保留与删除" }).click();
  await expect(page.getByText("7 天", { exact: true })).toBeVisible();
  await page.getByLabel(/保留天数/).fill("0");
  await expect(page.getByRole("button", { name: "保存保留期" })).toBeDisabled();
  await page.getByLabel(/保留天数/).fill("14");
  await action("保存保留期");
  expect(await preview()).toMatchObject({ retention_days: 14, state: "archived" });
  await action("批准删除");
  const grant = (await preview()).grant;
  expect(grant.request_digest).toMatch(/^[a-f0-9]{64}$/);
  const outsiderFile = process.env.RUNISLE_UI_TEST_OUTSIDER_FILE;
  if (!outsiderFile) throw new Error("An isolated second tenant is required.");
  const outsider = JSON.parse(await readFile(outsiderFile, "utf8")).token;
  const endpoint = "**/api/v1" + path + "/deletion";
  await page.route(endpoint, async (route) => {
    await route.continue({ headers: { ...route.request().headers(), authorization: "Bearer " + outsider } });
  });
  await page.getByRole("button", { name: "刷新预览" }).click();
  await expect(page.getByRole("alert")).toContainText("NOT_FOUND");
  await expect(page.getByRole("button", { name: "安排删除" })).toHaveCount(0);
  await expect(page.getByText(grant.request_digest, { exact: true })).toHaveCount(0);
  await page.unroute(endpoint);
  await page.getByRole("button", { name: "重试", exact: true }).click();
  await action("撤销授权");
  expect((await preview()).grant).toBeUndefined();
  await page.setViewportSize({ width: 390, height: 844 });
  await action("批准删除");
  await action("安排删除");
  await expect(page.getByText(/可取消截止时间/)).toContainText("UTC");
  expect(await preview()).toMatchObject({ state: "deleting", can_cancel: true });
  const hidden = await request.get("/api/v1" + path, { headers });
  expect(hidden.status()).toBe(404);
  await page.getByRole("link", { name: "全部项目" }).click();
  await page.getByRole("link", { name, exact: true }).click();
  await expect(page).toHaveURL(new RegExp(path + "/deletion$"));
  await expect(page.getByText("删除中", { exact: true })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1)).toBe(true);
  await action("取消删除");
  expect(await preview()).toMatchObject({ state: "archived", outcome: "cancelled" });
  await action("恢复项目");
  await expect(page.getByText("可用", { exact: true })).toBeVisible();
  const restored = await request.get("/api/v1" + path, { headers });
  expect(restored.status()).toBe(200);
  expect(await restored.json()).toMatchObject({ state: "active", project_revision_manifest_id: project.project_revision_manifest_id });
  expect(errors).toEqual([]);
});
