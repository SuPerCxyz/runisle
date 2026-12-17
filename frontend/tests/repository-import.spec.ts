import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("import the first explicitly approved Git source on a narrow screen", async ({ page }) => {
  const file = process.env.RUNISLE_IMPORT_FIXTURE;
  test.skip(!file, "Requires TestPostgresRemoteImportConsole");
  const input = JSON.parse(await readFile(file!, "utf8")) as {
    token: string; project: string; connection: string; remote: string; version: number;
  };
  const errors: string[] = [];
  const actions: string[] = [];
  page.on("pageerror", (err) => errors.push(err.name));
  page.on("request", req => {
    if (req.method() === "POST" && /\/(import|probe)$/.test(req.url())) actions.push(req.method());
  });
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/projects/" + input.project);
  await page.getByLabel("API Key").fill(input.token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page.getByText("项目尚无可用版本。", { exact: true })).toBeVisible();
  const open = page.getByRole("button", { name: "导入远端源码" });
  await open.click();
  const dialog = page.getByRole("dialog");
  await expect(dialog).toContainText(input.remote);
  await dialog.getByRole("button", { name: "取消" }).click();
  await expect(dialog).not.toBeVisible();
  expect(actions).toEqual([]);
  await open.click();
  const saved = page.waitForResponse(r => r.url().endsWith("/import") && r.request().method() === "POST");
  await dialog.getByRole("button", { name: "核验并导入 Git" }).click();
  const response = await saved;
  expect(response.status()).toBe(201);
  expect(response.request().headers()["if-match"]).toBe(JSON.stringify(String(input.version)));
  expect(response.request().postDataJSON()).toEqual({ source_type: "git_remote", project_kind: "git",
    repository_url: input.remote, credential_connection_id: input.connection });
  const published = (await response.json()).result_source_import;
  await expect(page.getByRole("link", { name: "查看导入记录" })).toBeVisible();
  await expect(page.getByText(published.project_revision_manifest_id, { exact: true })).toHaveCount(2);
  await page.getByRole("button", { name: "查看来源文件" }).click();
  await expect(page.getByRole("list", { name: "来源文件清单" })).toContainText("README");
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  expect(actions).toHaveLength(1);
  expect(errors).toEqual([]);
});
