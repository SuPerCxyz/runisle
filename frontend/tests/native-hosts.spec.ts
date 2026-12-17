import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("show empty Native Host registry for an unconfigured tenant", async ({ page }) => {
  test.skip(!!process.env.RUNISLE_UI_TEST_NATIVE_HOST, "Uses the no-Host deployment fixture.");
  const file = process.env.RUNISLE_UI_TEST_OUTSIDER_FILE;
  if (!file) throw new Error("Requires a dedicated console test tenant.");
  const token: string = JSON.parse(await readFile(file, "utf8")).token;
  await page.goto("/hosts");
  await page.getByLabel("API Key").fill(token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page.getByText("此租户尚未登记 Native Host。")).toBeVisible();
  await page.setViewportSize({ width: 390, height: 844 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
});

test("probe and drain a dedicated Native Host and re-enable placements", async ({ page, request }) => {
  const id = process.env.RUNISLE_UI_TEST_NATIVE_HOST;
  test.skip(!id, "Requires an isolated Native Host with no other clients.");
  const file = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  if (!file) throw new Error("Requires a private acceptance credential.");
  const token: string = JSON.parse(await readFile(file, "utf8")).token;
  const headers = { Authorization: "Bearer " + token };
  const mutation = () => ({ ...headers, "Idempotency-Key": randomUUID() });
  const path = "/api/v1/hosts/" + id;
  async function readHost() {
    const response = await request.get(path, { headers });
    expect(response.status()).toEqual(200);
    return response.json();
  }
  const original = await readHost();
  expect(original.scheduling).toBe("active");
  expect(original.health).toBe("online");
  await page.goto("/hosts");
  await page.getByLabel("API Key").fill(token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await page.getByRole("link", { name: id, exact: true }).click();
  const probe = page.waitForResponse((r) => r.url().endsWith(path + "/probe"));
  await page.getByRole("button", { name: "探测节点" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "探测 Native Host" }).click();
  const response = await probe;
  expect(response.status()).toBe(200);
  const evidence = await response.json();
  expect(evidence.capacity.kvm_verified).toBe(true);
  expect(evidence.capacity.jailer_version).toBe(evidence.capacity.firecracker_version);
  expect(evidence.capacity.available_memory_mib).toBeGreaterThan(0);
  expect(evidence.capacity.guest_disk_bytes).toBeGreaterThan(0);
  expect(Date.parse(evidence.last_heartbeat_at) >= Date.parse(original.last_heartbeat_at)).toBe(true);
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(page.getByText("单 Guest 磁盘")).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  const setMode = async (mode: string) => {
    await page.getByRole("button", { name: "编辑调度" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("调度模式").selectOption(mode);
    const saved = page.waitForResponse((r) => r.url().endsWith(path + "/scheduling"));
    await dialog.getByRole("button", { name: "保存调度" }).click();
    expect((await saved).status()).toBe(200);
    await expect(dialog).toHaveCount(0);
    expect((await readHost()).scheduling).toBe(mode);
  };
  try {
    await setMode("draining");
    const project = await request.post("/api/v1/projects", { headers: mutation(), data: { name: "Host " + randomUUID() } });
    expect(project.status()).toBe(201);
    const blocked = await request.post("/api/v1/sandboxes", { headers: mutation(), data: {
      project_id: (await project.json()).project_id, template_id: original.template_revision_id, vcpu: 1, memory_mb: 192,
    } });
    expect(blocked.status()).toBe(409);
    expect((await blocked.json()).code).toBe("NATIVE_HOST_UNSCHEDULABLE");
    await setMode("maintenance");
    await setMode("active");
    expect((await readHost()).version).toBe(original.version + 3);
  } finally {
    const latest = await readHost();
    if (latest.scheduling !== original.scheduling) {
      const reset = await request.patch(path + "/scheduling", {
        headers: { ...mutation(), "If-Match": JSON.stringify(String(latest.version)) }, data: { scheduling: original.scheduling },
      });
      expect(reset.status()).toBe(200);
    }
  }
});
