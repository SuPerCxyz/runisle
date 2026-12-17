import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("review, revoke and publish exactly one approved Git commit", async ({ page }) => {
  const fixture = process.env.RUNISLE_PUSH_FIXTURE;
  test.skip(!fixture, "Run the isolated TestPostgresRepositoryPushConsole fixture.");
  const { token, workspace, head, destination, remote } = JSON.parse(await readFile(fixture!, "utf8"));
  const errors: string[] = [];
  page.on("pageerror", e => errors.push(e.message));
  await page.goto("/workspaces/" + workspace);
  async function login() {
    await page.getByLabel("API Key").fill(token);
    await page.getByRole("button", { name: "登录", exact: true }).click();
  }
  await login();
  const button = (name: string) => page.getByRole("button", { name, exact: true });
  async function confirm(name: string) {
    await button(name).click();
    const dialog = page.getByRole("dialog", { name });
    if (name === "预览推送") {
      await expect(dialog).toContainText(remote);
      await dialog.getByLabel("目标分支全名").fill(destination);
    } else if (name !== "撤销推送批准") {
      for (const value of [remote, head, destination, "新建分支", "暂存区及工作树"]) await expect(dialog).toContainText(value);
    }
    await dialog.getByRole("button", { name, exact: true }).click();
    await expect(dialog).toBeHidden();
  }
  await confirm("预览推送");
  await confirm("批准推送");
  await expect(button("执行推送")).toBeVisible();
  await page.reload();
  await login();
  await confirm("撤销推送批准");
  await expect(button("执行推送")).toHaveCount(0);
  await page.setViewportSize({width:390,height:844});
  await confirm("预览推送");
  await confirm("批准推送");
  await expect(button("执行推送")).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth)).toBeTruthy();
  await confirm("执行推送");
  await expect(page.getByText("已核实远端提交")).toBeVisible({timeout: 12000});
  await expect(button("执行推送")).toHaveCount(0);
  await page.reload();
  await login();
  await expect(page.getByText("已核实远端提交")).toBeVisible();
  await page.getByRole("link", { name:"查看推送操作" }).click();
  await expect(page.getByText("成功", {exact:true}).first()).toBeVisible();
  expect(errors).toEqual([]);
});
