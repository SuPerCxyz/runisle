import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("administer repository references and invalidate old connections", async ({ page, request }) => {
  test.skip(process.env.RUNISLE_UI_TEST_REPOSITORY_SECRETS !== "1", "Requires isolated repository fixtures");
  const file = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  if (!file) throw new Error("Use an isolated console tenant.");
  const headers = { Authorization: "Bearer " + JSON.parse(await readFile(file, "utf8")).token };
  await page.goto("/settings");
  await page.getByLabel("API Key").fill(headers.Authorization.slice(7));
  await page.getByRole("button", { name: "登录", exact: true }).click();
  const dialog = page.getByRole("dialog");
  const list = page.getByRole("list", { name: "凭据引用列表" });
  async function activate(title: string, source: string) {
    await page.getByRole("button", { name: title }).click();
    await dialog.getByLabel("凭据源").selectOption(source);
    await expect(dialog).toContainText("fixture-repository");
    await expect(dialog).toContainText("127.0.0.1");
    await expect(dialog).not.toContainText("fixture-login");
    const reply = page.waitForResponse((res) => res.url().includes("/secret-refs") && res.request().method() === "POST");
    await dialog.getByRole("button", { name: title }).click();
    const res = await reply;
    expect(res.ok()).toBeTruthy();
    const body = await res.text();
    for (const sensitive of ["token_file", "fixture-login", "private_config", "fingerprint"]) {
      expect(body.includes(sensitive)).toBeFalsy();
    }
    const connection = JSON.parse(body);
    await expect(list).toContainText(connection.credential_connection_id);
    return connection;
  }
  const first = await activate("启用引用", "first");
  await list.getByRole("link", { name: "fixture-project" }).click();
  await expect(page.getByText(first.credential_connection_id, { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "探测私有远端" }).click();
  await expect(page.getByRole("status").filter({ hasText: "无法访问远端" })).toBeVisible();
  await page.goBack();
  const rotated = await activate("轮换凭据", "replacement");
  expect(rotated.secret_ref).toBe(first.secret_ref);
  expect(rotated.credential_connection_id).not.toBe(first.credential_connection_id);
  await expect(list).toContainText("v2");
  const probe = async (id: string) => request.post("/api/v1/repositories/probe", {
    headers, data: { repository_id: "fixture-repository", credential_connection_id: id, check_remote: false },
  });
  expect((await probe(first.credential_connection_id)).status()).toBe(404);
  expect((await probe(rotated.credential_connection_id)).status()).toBe(200);
  await list.getByRole("button", { name: "版本历史" }).click();
  const history = list.getByRole("list", { name: "生效记录" });
  await expect(history).toContainText("已轮换");
  await expect(history).toContainText(first.credential_connection_id);
  await page.setViewportSize({ width: 390, height: 844 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  await list.getByRole("button", { name: "撤销", exact: true }).click();
  await expect(dialog).toContainText("无法恢复");
  await dialog.getByRole("button", { name: "撤销引用" }).click();
  await expect(list).toContainText("已撤销");
  await expect(list.getByRole("button", { name: "撤销", exact: true })).toHaveCount(0);
  await page.reload();
  await page.getByLabel("API Key").fill(headers.Authorization.slice(7));
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(list).toContainText("已撤销");
  expect((await probe(rotated.credential_connection_id)).status()).toBe(404);
  const logs = await (await request.get("/api/v1/audit-logs", { headers })).json();
  const actions = logs.items.map((row: { action: string }) => row.action);
  for (const event of ["secret.create", "secret.probe", "secret.rotate", "secret.revoke"]) expect(actions).toContain(event);
});
