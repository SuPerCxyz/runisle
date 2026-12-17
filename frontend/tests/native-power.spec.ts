import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("extend a Native running budget and cold-start a saved workspace", async ({ page, request }) => {
  const template = process.env.RUNISLE_UI_TEST_NATIVE_POWER_TEMPLATE;
  test.skip(!template, "Requires a dedicated Native Guest with graceful shutdown.");
  test.setTimeout(105_000);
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
  const ws = await post("/workspaces", { project_id: project.project_id, name: "Saved files", base_revision: project.project_revision_manifest_id });
  const created = await post("/sandboxes", { project_id: project.project_id, template_id: template,
    workspace_ids: [ws.workspace_id], lifecycle_policy: { max_runtime_seconds: 120 } }, 202);
  const path = "/sandboxes/" + created.resource_id;
  const readiness = () => get(path + "/readiness");
  let expired = false;
  try {
    await wait(created.operation_id);
    const write = await request.put(api + path + "/files", { headers: mutation(),
      data: { path: "marker", content: "saved by stop", encoding: "utf8", expected_sha256: null } });
    expect(write.status(), write.ok() ? undefined : await write.text()).toBe(200);
    const hash = (await write.json()).content_sha256;
    const initial = await get(path);
    const origin = await readiness();
    await page.goto(path);
    await page.getByLabel("API Key").fill(token);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    const click = (name: string) => page.getByRole("button", { name, exact: true }).click();
    await click("延长运行预算");
    const form = page.getByRole("dialog", { name: "确认延长运行预算" });
    await form.getByLabel("增加秒数").fill("20");
    const extension = page.waitForResponse((r) => r.url().endsWith(path + "/extend-ttl"));
    await form.getByRole("button", { name: "确认延长运行预算" }).click();
    expect((await extension).status()).toBe(200);
    await expect(form).toHaveCount(0);
    await expect(page.getByText("140 秒", { exact: true })).toBeVisible();
    const budget = (await readiness()).runtime_budget;
    expect(budget.max_runtime_seconds).toBe(140);
    expect(budget.last_activity_at).toBe(origin.runtime_budget.last_activity_at);
    const action = async (label: string, endpoint: string) => {
      await click(label);
      const pending = page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith(path + "/" + endpoint));
      await page.getByRole("dialog", { name: label }).getByRole("button", { name: label, exact: true }).click();
      const receipt = await pending;
      expect(receipt.status(), receipt.ok() ? undefined : await receipt.text()).toBe(202);
      return wait((await receipt.json()).operation_id);
    };
    const stopped = await action("停止沙箱", "stop");
    expect(stopped.result_checkpoint.checkpoint_generation).toBe(1);
    expect((await get(path)).state).toBe("STOPPED");
    expect((await get("/workspaces/" + ws.workspace_id)).writer_lease_owner).toBeNull();
    const elapsed = (await readiness()).runtime_budget.running_elapsed_seconds;
    expect(elapsed).toBeGreaterThan(0);
    let incarnation = origin.incarnation_id;
    let provider = initial.provider_sandbox_id;
    for (const [label, endpoint] of [["启动沙箱", "start"], ["重启沙箱", "reboot"]]) {
      const op = await action(label, endpoint);
      if (endpoint === "reboot") expect(op.result_checkpoint.checkpoint_generation).toBe(1);
      const box = await get(path);
      const current = await readiness();
      expect(box.state).toBe("RUNNING");
      expect(box.hard_expires_at).toBe(initial.hard_expires_at);
      expect(box.provider_sandbox_id).not.toBe(provider);
      expect(current.incarnation_id).not.toBe(incarnation);
      expect(current.runtime_budget.running_elapsed_seconds).toBeGreaterThanOrEqual(elapsed);
      expect(current.runtime_budget.max_runtime_seconds).toBe(140);
      expect(current.workspace_ready).toBe(true);
      expect(current.guest_agent_ready).toBe(true);
      expect((await get(path + "/files?path=marker")).sha256).toBe(hash);
      incarnation = current.incarnation_id;
      provider = box.provider_sandbox_id;
      await expect(page.getByRole("button", { name: "重启沙箱", exact: true })).toBeEnabled();
    }
    await action("停止沙箱", "stop");
    const originalCheckpoint = (await get("/workspaces/" + ws.workspace_id)).last_checkpoint_id;
    const binding = async (label: string, method: string, target: string) => {
      await click(label);
      const dialog = page.getByRole("dialog", { name: label });
      if (method === "POST") await expect(dialog).toContainText("可能产生费用");
      const response = page.waitForResponse((r) => r.request().method() === method && r.url().endsWith(target));
      await dialog.getByRole("button", { name: label, exact: true }).click();
      const result = await response;
      expect(result.status(), result.ok() ? undefined : await result.text()).toBe(method === "POST" ? 202 : 200);
      return wait((await result.json()).operation_id);
    };
    const mounts = "/workspaces/" + ws.workspace_id + "/attachments";
    const detach = await binding("解除工作副本绑定", "DELETE", mounts + "/" + created.resource_id);
    expect(detach.observed_mount_state).toBe("detached");
    expect((await get(path)).workspace_ids).toHaveLength(0);
    expect((await get("/workspaces/" + ws.workspace_id)).last_checkpoint_id).toBe(originalCheckpoint);
    await page.setViewportSize({ width: 390, height: 844 });
    await page.getByLabel("选择已保存的工作副本").selectOption(ws.workspace_id);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
    const restored = await binding("绑定并启动沙箱", "POST", mounts);
    expect(restored.observed_mount_state).toBe("materialized");
    expect((await get(path)).workspace_ids).toEqual([ws.workspace_id]);
    expect((await readiness()).workspace_ready).toBe(true);
    expect((await get(path + "/files?path=marker")).sha256).toBe(hash);
    await expect(page.getByRole("button", { name: "重启沙箱", exact: true })).toBeEnabled();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
    // Verify the policy toggle, save, data window and hard stop on a real
    // dedicated Guest. An unchanged checkpoint remains attached to the parent.
    const editSchedule = async (enabled: boolean) => {
      await click("设置期限与提醒");
      const dialog = page.getByRole("dialog", { name: "保存期限与提醒" });
      const checkbox = dialog.getByLabel("回收前尝试保存工作副本");
      await checkbox.setChecked(enabled);
      if (enabled) {
        const date = new Date(Date.now() + 13_000);
        const local = new Date(date.valueOf() - date.getTimezoneOffset() * 60_000).toISOString().slice(0, 19);
        await dialog.getByLabel("删除时间（本地时间）").fill(local);
      }
      const response = page.waitForResponse((r) => r.request().method() === "PATCH" && r.url().endsWith(path + "/lifecycle-policy"));
      await dialog.getByRole("button", { name: "保存期限与提醒" }).click();
      expect((await response).status()).toBe(200);
      await expect(dialog).toHaveCount(0);
      expect((await readiness()).checkpoint_before_delete).toBe(enabled);
    };
    await editSchedule(false);
    const lastWrite = await request.put(api + path + "/files", { headers: mutation(),
      data: { path: "marker", content: "persisted before reclamation", encoding: "utf8", expected_sha256: hash } });
    expect(lastWrite.status()).toBe(200);
    const before = (await readiness()).runtime_budget.last_activity_at;
    await page.reload();
    await page.getByLabel("API Key").fill(token);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    await editSchedule(true);
    const workspace = () => get("/workspaces/" + ws.workspace_id);
    await expect.poll(async () => (await workspace()).last_checkpoint_id, { timeout: 12_000 }).not.toBe(originalCheckpoint);
    const confirmed = await workspace();
    expect(confirmed.checkpoint_generation).toBe(confirmed.current_generation);
    expect((await readiness()).runtime_budget.last_activity_at).toBe(before);
    await expect.poll(async () => (await get(path)).state, { timeout: 28_000 }).toBe("DELETED");
    expired = true;
    const evidence = (await readiness()).hard_expiry;
    expect(evidence.save_state).toBe("idle");
    expect(evidence.last_checkpoint_id).toBe(confirmed.last_checkpoint_id);
    expect(evidence.native_recovery?.size_bytes).toBeGreaterThan(0);
    await page.reload();
    await page.getByLabel("API Key").fill(token);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    await expect(page.getByText("回收前保存", { exact: true })).toBeVisible();
    await expect(page.getByText("未确认时段起点", { exact: true })).toBeVisible();
    await expect(page.getByText("停机确认时间", { exact: true })).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  } finally {
    if (!expired && (await get(path)).state !== "DELETED") {
      const deleted = await request.delete(api + path, { headers: mutation(), data: {} });
      expect(deleted.status()).toBe(202);
      await wait((await deleted.json()).operation_id);
    }
  }
});
