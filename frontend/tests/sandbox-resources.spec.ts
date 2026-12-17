import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("size an explicit Native sandbox without carrying values into a pinned plan", async ({ page, request, baseURL }) => {
  const template = process.env.RUNISLE_UI_TEST_NATIVE_COMPUTE_TEMPLATE;
  const credentials = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  test.skip(!template || !credentials, "Requires an isolated Native fixture with one vCPU and 1024 MiB available.");
  if (!baseURL || new URL(baseURL).hostname !== "127.0.0.1") throw new Error("Requires a private loopback test endpoint.");
  const { token } = JSON.parse(await readFile(credentials!, "utf8"));
  const headers = { Authorization: "Bearer " + token };
  const name = "Compute " + randomUUID();
  const created = await request.post("/api/v1/projects", {
    headers: { ...headers, "Idempotency-Key": randomUUID() }, data: { name }, maxRedirects: 0,
  });
  expect(created.status()).toBe(201);
  const { project_id } = await created.json();
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/sandboxes");
  await page.getByLabel("API Key").fill(token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await page.getByRole("button", { name: "新建沙箱" }).click();
  const dialog = page.getByRole("dialog", { name: "新建沙箱" });
  await dialog.getByLabel("沙箱名称").fill(name);
  const choose = dialog.getByLabel("模板修订", { exact: true });
  const project = dialog.getByLabel("项目", { exact: true });
  const plan = dialog.getByLabel(/固定环境计划 ID/);
  const cpu = dialog.getByLabel("vCPU", { exact: true });
  const memory = dialog.getByLabel("内存（MiB）", { exact: true });
  const size = dialog.getByRole("button", { name: /编译程序/ });
  const submit = dialog.getByRole("button", { name: "新建沙箱" });
  await project.selectOption(project_id);
  await choose.selectOption(template!);
  await expect(memory).toHaveValue("");
  await memory.fill("127");
  await expect(dialog.getByRole("alert")).toContainText("128");
  await expect(submit).toBeDisabled();
  await size.click();
  await expect(cpu).toHaveValue("1");
  await expect(memory).toHaveValue("1024");
  await plan.fill("fixed");
  await expect(memory).toHaveCount(0);
  await plan.fill("");
  await expect(memory).toHaveValue("");
  await cpu.fill("257");
  await expect(submit).toBeDisabled();
  await choose.selectOption("@automatic");
  await expect(cpu).toHaveCount(0);
  await choose.selectOption(template!);
  await expect(cpu).toHaveValue("");
  await size.click();
  await project.selectOption("");
  await expect(memory).toHaveCount(0);
  await project.selectOption(project_id);
  await choose.selectOption(template!);
  await expect(memory).toHaveValue("");
  await size.click();
  await dialog.getByLabel("最大累计运行秒数").fill("90");
  await expect(submit).toBeEnabled();
  const [result] = await Promise.all([
    page.waitForResponse((r) => r.url().endsWith("/api/v1/sandboxes") && r.request().method() === "POST"),
    submit.click(),
  ]);
  expect(result.status()).toBe(202);
  expect(result.request().postDataJSON()).toMatchObject({ project_id, template_id: template, vcpu: 1, memory_mb: 1024 });
  const { resource_id } = await result.json();
  expect(resource_id).toMatch(/^sandbox_[a-z0-9]+$/);
  const path = "/api/v1/sandboxes/" + resource_id;
  const read = async (suffix = "") => {
    const response = await request.get(path + suffix, { headers, maxRedirects: 0 });
    expect(response.status()).toBe(200);
    return response.json();
  };
  try {
    await expect.poll(async () => (await read()).state, { timeout: 25_000 }).toBe("RUNNING");
    await expect(page.getByText("1024 MiB", { exact: true }).first()).toBeVisible();
    expect(await read()).toMatchObject({ project_id, state: "RUNNING", vcpu: 1, memory_mb: 1024,
      sandbox_id: resource_id, template_revision_id: template });
  } finally {
    const sandbox = await read();
    expect(sandbox).toMatchObject({ project_id, sandbox_id: resource_id, template_revision_id: template });
    expect(sandbox.workspace_ids ?? []).toEqual([]);
    expect((await read("/readiness")).display_name).toBe(name);
    if (sandbox.state === "RUNNING") {
      const removed = await request.delete(path, {
        headers: { ...headers, "Idempotency-Key": randomUUID(), "If-Match": JSON.stringify(String(sandbox.version)) },
        maxRedirects: 0,
      });
      expect(removed.status()).toBe(202);
      await expect.poll(async () => (await read()).state, { timeout: 20_000 }).toBe("DELETED");
    } else {
      expect(sandbox.state).toBe("DELETED");
    }
  }
});
