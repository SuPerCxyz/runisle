import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("select an available replica and refuse a pinned draining owner", async ({ page, request }) => {
  const project = process.env.RUNISLE_UI_TEST_PLACEMENT_PROJECT;
  const closedPlan = process.env.RUNISLE_UI_TEST_PLACEMENT_PLAN;
  const file = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  test.skip(!project || !closedPlan || !file, "Requires two test-only Native Host fixtures.");
  const token = JSON.parse(await readFile(file!, "utf8")).token;
  const headers = { Authorization: "Bearer " + token };
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/sandboxes");
  await page.getByLabel("API Key").fill(token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await page.getByRole("button", { name: "新建沙箱" }).click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("沙箱名称").fill("核验节点");
  await dialog.getByLabel("项目", { exact: true }).selectOption(project!);
  await dialog.getByLabel("模板修订").selectOption("@automatic");
  await expect(dialog.getByText(/相同构建优先/)).toBeVisible();
  await dialog.getByLabel("最大累计运行秒数").fill("150");
  const fixed = dialog.getByLabel(/固定环境计划 ID/);
  await fixed.fill(closedPlan!);
  await expect(dialog.getByLabel("模板修订")).toBeDisabled();
  const submit = async () => {
    const response = page.waitForResponse((r) => r.url().endsWith("/api/v1/sandboxes") && r.request().method() === "POST");
    await dialog.getByRole("button", { name: "新建沙箱" }).click();
    return response;
  };
  const refused = await submit();
  expect(refused.status()).toBe(409);
  await expect(dialog.getByRole("alert")).toContainText("节点正在排空");
  await expect(dialog.getByLabel("沙箱名称")).toHaveValue("核验节点");
  await fixed.fill("");
  const accepted = await submit();
  expect(accepted.status()).toBe(202);
  const body = accepted.request().postDataJSON();
  expect(body).toMatchObject({ environment_request: { mode: "auto" }, lifecycle_policy: { max_runtime_seconds: 150 } });
  expect(body).not.toHaveProperty("template_id");
  expect(body).not.toHaveProperty("plan_id");
  const receipt = await accepted.json();
  const url = "/api/v1/sandboxes/" + receipt.resource_id;
  try {
    await expect.poll(async () => (await (await request.get(url, { headers })).json()).state).toBe("RUNNING");
    const sandbox = await (await request.get(url, { headers })).json();
    expect(sandbox.runtime_instance_id).toBe("node-b");
    expect(sandbox.plan_id).not.toBe(closedPlan);
    await expect(page.getByText(sandbox.plan_id, { exact: true })).toBeVisible();
    await expect(page.getByRole("link", { name: "node-b", exact: true })).toBeVisible();
    const readiness = await (await request.get(url + "/readiness", { headers })).json();
    expect(readiness.runtime_budget.max_runtime_seconds).toBe(150);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  } finally {
    const removal = await request.delete(url, { headers: { ...headers, "Idempotency-Key": randomUUID() }, data: {} });
    expect(removal.status()).toBe(202);
    await expect.poll(async () => (await (await request.get(url, { headers })).json()).state).toBe("DELETED");
  }
});
