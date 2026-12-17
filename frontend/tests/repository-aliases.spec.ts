import { readFile } from "node:fs/promises";
import { test, expect } from "@playwright/test";

test("map an SSH alias to a trusted repository without using SSH transport", async ({ page, request }) => {
  test.skip(process.env.RUNISLE_UI_TEST_REPOSITORY_SECRETS !== "1", "Requires isolated Git fixtures");
  const file = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  if (!file) throw new Error("Use isolated tenant fixtures.");
  const token = JSON.parse(await readFile(file, "utf8")).token;
  const headers = { Authorization: "Bearer " + token };
  await page.goto("/projects/fixture-project");
  await page.getByLabel("API Key").fill(token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  const dialog = page.getByRole("dialog");
  const aliases = page.getByRole("list", { name: "仓库地址历史" });
  const old = "git@work-git:team/App.git";
  const next = "ssh://git@git.example.invalid:2222/Team/App.git";
  const resolve = async (raw: string) => (await (await request.post("/api/v1/projects/resolve", {
    headers, data: { hints: { repository_url: raw } },
  })).json()).status;
  expect(await resolve(old)).toBe("unknown");
  await page.getByRole("button", { name: "登记自托管仓库" }).click();
  await expect(dialog).toContainText("不授予推送权限");
  await dialog.getByLabel("本项目的仓库 ID").fill("fixture-repository");
  await dialog.getByLabel("自托管实例 ID").fill("example");
  await dialog.getByLabel("服务端稳定仓库 ID").fill("example100");
  await dialog.getByLabel("准确的 HTTPS 地址").fill("https://127.0.0.1:1/team/App.git");
  await dialog.getByLabel("SSH 别名", { exact: false }).fill(old);
  await dialog.getByLabel("截止时间", { exact: false }).fill("2090-01-01T12:00");
  await dialog.getByRole("button", { name: "确认可信映射" }).click();
  await expect(aliases).toContainText(old);
  await expect(aliases).toContainText("管理员登记");
  expect(await resolve(old)).toBe("matched");
  expect(await resolve(next)).toBe("unknown");
  await aliases.getByRole("button", { name: "更新地址" }).click();
  await dialog.getByLabel("SSH 别名", { exact: false }).fill(next);
  await dialog.getByLabel("截止时间", { exact: false }).fill("2090-02-01T12:00");
  await dialog.getByRole("button", { name: "确认可信映射" }).click();
  await expect(aliases).toContainText(next);
  await expect(aliases).toContainText("旧地址");
  expect(await resolve(old)).toBe("unknown");
  expect(await resolve(next)).toBe("matched");
  await page.setViewportSize({ width: 390, height: 844 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  const row = page.getByRole("listitem").filter({ hasText: "example / identity_" }).filter({ has: page.getByRole("button", { name: "撤销身份" }) });
  await row.getByRole("button", { name: "撤销身份" }).click();
  await dialog.getByRole("button", { name: "撤销项目身份" }).click();
  await expect(aliases).toContainText("已撤销");
  expect(await resolve(next)).toBe("unknown");
});
