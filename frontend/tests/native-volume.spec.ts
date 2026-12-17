import { randomUUID } from "node:crypto";
import { readFile, writeFile, stat } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("attach a local volume, grow it and restore an independent sealed backup", async ({ page, request }) => {
  const template = process.env.RUNISLE_UI_TEST_NATIVE_VOLUME_TEMPLATE;
  test.skip(!template, "Requires a dedicated Native Guest with graceful shutdown.");
  test.setTimeout(132_000);
  const file = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  if (!file) throw new Error("Provide a private acceptance credential.");
  const token = JSON.parse(await readFile(file, "utf8")).token as string;
  const headers = { Authorization: "Bearer " + token };
  const mutation = () => ({ ...headers, "Idempotency-Key": randomUUID() });
  const api = "/api/v1";
  const post = async (path: string, data: object, status = 201) => {
    const r = await request.post(api + path, { headers: mutation(), data });
    expect(r.status(), r.ok() ? undefined : await r.text()).toBe(status);
    return r.json();
  };
  const get = async (path: string) => {
    const r = await request.get(api + path, { headers });
    expect(r.status(), r.ok() ? undefined : await r.text()).toBe(200);
    return r.json();
  };
  const wait = async (operation: string) => {
    await expect.poll(async () => {
      const current = await get("/operations/" + operation);
      if (current.state === "failed") throw new Error(current.error_code + " " + current.error_message);
      return current.state;
    }, { timeout: 32_000 }).toBe("succeeded");
    return get("/operations/" + operation);
  };
  const project = await post("/projects", { name: "Power " + randomUUID() });
  const created = await post("/sandboxes", {
    project_id: project.project_id, template_id: template, lifecycle_policy: { max_runtime_seconds: 120 },
  }, 202);
  const path = "/sandboxes/" + created.resource_id;
  const readiness = () => get(path + "/readiness");
  const stop = async () => wait((await post(path + "/stop", {}, 202)).operation_id);
  const write = async (marker: string, expected: string | null = null) => {
    const r = await request.put(api + path + "/files", { headers: mutation(),
      data: { path: "marker", content: marker, encoding: "utf8", expected_sha256: expected } });
    expect(r.status(), r.ok() ? undefined : await r.text()).toBe(200);
    return (await r.json()).content_sha256;
  };
  const click = (label: string) => page.getByRole("button", { name: label, exact: true }).first().click();
  const submit = async (label: string, target: string, method = "POST") => {
    const dialog = page.getByRole("dialog", { name: label });
    const result = page.waitForResponse((r) => r.url().endsWith(api + target) && r.request().method() === method);
    await dialog.getByRole("button", { name: label, exact: true }).click();
    const r = await result;
    expect(r.status(), r.ok() ? undefined : await r.text()).toBe(method === "DELETE" ? 200 : 202);
    const op = await r.json();
    await wait(op.operation_id);
    return op;
  };
  const attach = async (volume: string, size: number) => {
    await click("挂载并启动沙箱");
    const dialog = page.getByRole("dialog", { name: "挂载并启动沙箱" });
    await expect(dialog).toContainText("可能产生费用");
    await dialog.getByLabel("已停机沙箱 ID").fill(created.resource_id);
    await submit("挂载并启动沙箱", volume + "/attachments");
    const current = await get(volume);
    expect(current.attached_sandbox_id).toBe(created.resource_id);
    expect(current.observed_mount_state).toBe("mounted");
    expect(current.verified_size_mb).toBe(size);
    expect((await readiness()).volume_id).toBe(current.volume_id);
  };
  const detach = async (volume: string) => {
    await stop();
    await click("卸载");
    await submit("卸载持久卷", volume + "/attachments/" + created.resource_id, "DELETE");
    expect((await get(volume)).state).toBe("available");
  };
  try {
    await wait(created.operation_id);
    expect((await readiness()).persistent_volumes).toBe(true);
    await stop();
    await page.goto("/volumes");
    await page.getByLabel("API Key").fill(token);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    await click("创建持久卷");
    const dialog = page.getByRole("dialog", { name: "创建持久卷" });
    await dialog.getByLabel("卷名称").fill("Attached volume");
    await dialog.getByLabel("磁盘容量（MiB）").fill("63");
    await expect(dialog.getByRole("button", { name: "创建持久卷", exact: true })).toBeDisabled();
    await dialog.getByLabel("磁盘容量（MiB）").fill("64");
    const disk = "/volumes/" + (await submit("创建持久卷", "/volumes")).resource_id;
    await attach(disk, 64);
    const hash = await write("volume proof");
    await detach(disk);
    await click("扩容");
    await page.getByRole("dialog").getByLabel("磁盘容量（MiB）").fill("96");
    await submit("扩容持久卷", disk, "PATCH");
    expect((await get(disk)).verified_size_mb).toBe(64);
    await attach(disk, 96);
    expect((await get(path + "/files?path=marker")).sha256).toBe(hash);
    await detach(disk);
    await click("创建备份");
    await page.getByRole("dialog").getByLabel("副本名称").fill("Sealed backup");
    const backup = "/volumes/" + (await submit("创建备份", disk + "/backup")).resource_id;
    const digest = (await get(backup)).sha256;
    expect(digest).toMatch(/^[0-9a-f]{64}$/);
    const control = process.env.RUNISLE_UI_TEST_NATIVE_VOLUME_CONTROL;
    if (control) {
      await writeFile(control + "/reinstall", "", { flag: "wx" });
      await expect.poll(() => stat(control + "/reinstalled").then(() => true, () => false), { timeout: 18_000 }).toBe(true);
      const host = "/hosts/" + encodeURIComponent((await get(backup)).storage_profile_id);
      const refreshed = await post(host + "/probe", {}, 200);
      expect(refreshed.health, refreshed.health_reason).toBe("online");
    }
    await click("校验");
    await submit("校验整盘", backup + "/verify");
    expect((await get(backup)).sha256).toBe(digest);
    await page.setViewportSize({ width: 390, height: 844 });
    await click("恢复到新卷");
    await page.getByRole("dialog").getByLabel("副本名称").fill("Restored volume");
    const restored = "/volumes/" + (await submit("恢复到新卷", backup + "/restore")).resource_id;
    expect((await get(restored)).sha256).toBe(digest);
    await attach(restored, 96);
    expect((await get(path + "/files?path=marker")).sha256).toBe(hash);
    await write("clone changed", hash);
    await detach(restored);
    await click("Attached volume");
    await attach(disk, 96);
    expect((await get(path + "/files?path=marker")).sha256).toBe(hash);
    await detach(disk);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  } finally {
    const deleted = await request.delete(api + path, { headers: mutation(), data: {} });
    expect(deleted.status()).toBe(202);
    await wait((await deleted.json()).operation_id);
  }
});
