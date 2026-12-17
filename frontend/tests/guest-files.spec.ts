import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("manage a Native Guest directory, inspect live processes and terminate a verified execution", async ({ page, request }) => {
  const template = process.env.RUNISLE_UI_TEST_NATIVE_FILES_TEMPLATE;
  test.skip(!template, "Requires an isolated Native Guest with the workspace agent and BusyBox.");
  test.setTimeout(100_000);
  const credential = async (name: string) => {
    const file = process.env[name];
    if (!file) throw new Error("A private acceptance credential file is required.");
    return (JSON.parse(await readFile(file, "utf8")) as { token: string }).token;
  };
  const token = await credential("RUNISLE_UI_TEST_ADMIN_FILE");
  const outsider = await credential("RUNISLE_UI_TEST_OUTSIDER_FILE");
  const plain = { Authorization: `Bearer ${token}` };
  const mutation = () => ({ ...plain, "Idempotency-Key": randomUUID() });
  const root = "/api/v1";
  const post = async (path: string, data: object, status: number, headers: Record<string,string> = mutation()) => {
    const receipt = await request.post(root + path, { data, headers });
    expect(receipt.status(), receipt.ok() ? undefined : await receipt.text()).toBe(status);
    return receipt.json();
  };
  const get = async (path: string) => {
    const receipt = await request.get(root + path, { headers: plain });
    expect(receipt.status(), receipt.ok() ? undefined : await receipt.text()).toBe(200);
    return receipt.json();
  };
  const wait = async (id: string) => {
    await expect.poll(async () => {
      const op = await get("/operations/" + id);
      if (op.state === "failed") throw new Error(op.error_code + " " + op.error_message);
      return [op.state, op.error_code];
    }, { timeout: 34_000 }).toEqual(["succeeded", null]);
  };
  const host = process.env.RUNISLE_UI_TEST_NATIVE_HOST;
  if (host) {
    // Observe the regular five-second heartbeat. Do not force an administrative probe.
    const hostPath = "/hosts/" + encodeURIComponent(host);
    const initial = await get(hostPath);
    expect(initial.reserved_guests).toBe(0);
    const started = Date.now();
    await expect.poll(async () => {
      const current = await get(hostPath);
      return [current.scheduling, current.health, current.reserved_guests, current.capacity.active_guests,
        Date.parse(current.last_heartbeat_at) > Date.parse(initial.last_heartbeat_at)];
    }, { timeout: 14_000 }).toEqual(["active", "online", 0, 0, true]);
    console.log("Host heartbeat refreshed", { previousActive: initial.capacity.active_guests, waitMs: Date.now() - started });
  }
  const project = await post("/projects", { name: "Guest file acceptance " + randomUUID() }, 201);
  await page.goto("/sandboxes");
  await page.getByLabel("API Key").fill(token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await page.getByRole("button", { name: "新建沙箱" }).click();
  const form = page.getByRole("dialog", { name: "新建沙箱" });
  await form.getByLabel("沙箱名称").fill("Native 文件实测");
  await form.getByLabel("项目", { exact: true }).selectOption(project.project_id);
  await form.getByLabel("模板修订").selectOption(template!);
  const create = page.waitForResponse((r) => r.url().endsWith(root + "/sandboxes") && r.request().method() === "POST");
  await form.getByRole("button", { name: "新建沙箱" }).click();
  const response = await create;
  expect(response.status(), response.ok() ? undefined : await response.text()).toBe(202);
  const created = await response.json();
  const id = created.resource_id;
  const box = "/sandboxes/" + id;
  let active = "";
  try {
    await wait(created.operation_id);
    const mcp = async (method: string, params: { name?: string; arguments?: object }) => {
      const endpoint = process.env.RUNISLE_UI_API_ORIGIN;
      if (!endpoint) throw new Error("MCP requires the configured API origin.");
      const version = "2026-07-28";
      const headers: Record<string, string> = { ...plain, Accept: "application/json, text/event-stream",
        "MCP-Protocol-Version": version, "Mcp-Method": method };
      if (params.name) headers["Mcp-Name"] = params.name;
      const reply = await request.post(endpoint + "/mcp", {
        headers,
        data: { jsonrpc: "2.0", id: randomUUID(), method, params: { ...params, _meta: {
          "io.modelcontextprotocol/protocolVersion": version,
          "io.modelcontextprotocol/clientInfo": { name: "runisle-files-acceptance", version: "1.0.0" },
          "io.modelcontextprotocol/clientCapabilities": {},
        } } },
      });
      expect(reply.status(), reply.ok() ? undefined : await reply.text()).toBe(200);
      const text = await reply.text();
      if (reply.headers()["content-type"].includes("text/event-stream")) {
        const packet = text.split("\n").find((line) => line.startsWith("data: "));
        expect(packet).toBeTruthy();
        return JSON.parse(packet!.slice(6)).result;
      }
      return JSON.parse(text).result;
    };
    const tool = async (name: string, args: object = {}, status = "ok") => {
      const result = (await mcp("tools/call", { name, arguments: { sandbox_id: id, ...args } })).structuredContent;
      expect([result.status, result.error?.code]).toEqual([status, undefined]);
      return result.data;
    };
    const tools = (await mcp("tools/list", {})).tools.map((t: { name: string }) => t.name);
    expect(tools).toEqual(expect.arrayContaining(["sandbox_list_files", "sandbox_mkdir", "sandbox_watch_directory",
      "sandbox_delete_file", "sandbox_process_list", "sandbox_process_kill", "sandbox_logs_get", "sandbox_metrics_get"]));
    const outsiderHeaders = { Authorization: `Bearer ${outsider}` };
    for (const endpoint of ["/files/list?path=.", "/files/watch?path=.", "/processes", "/metrics", "/logs?source=execution"]) {
      expect((await request.get(root + box + endpoint, { headers: outsiderHeaders })).status()).toBe(404);
    }
    const denied = await post(box + "/files/delete", { path: "test.txt" }, 404, { ...mutation(), ...outsiderHeaders });
    expect(denied.code).toBe("NOT_FOUND");
    expect((await request.get(root + box + "/metrics?step_seconds=1", { headers: plain })).status()).toBe(422);
    const viewer = await post("/users", { name: "Guest observer " + randomUUID(), role: "viewer" }, 201);
    const access = await post("/api-keys", { user_id: viewer.user_id, name: "Guest observer",
      expires_at: new Date(Date.now() + 600000).toISOString() }, 201);
    const deniedMutation = async (uri: string, data: object) => {
      const result = await request.post(root + box + uri, {
        headers: { ...mutation(), Authorization: `Bearer ${access.token}` }, data,
      });
      expect(result.status()).toBe(403);
    };
    await deniedMutation("/files/delete", { path: "test.txt" });
    await deniedMutation("/processes/kill", { execution_id: "exec_other", pid: 42, signal: "KILL" });
    const initial = await tool("sandbox_watch_directory", { path: "." });
    const mkdir = { path: "folder", idempotency_key: randomUUID() };
    await tool("sandbox_mkdir", mkdir);
    const replay = await post(box + "/files/mkdir", { path: mkdir.path }, 201, { ...plain, "Idempotency-Key": mkdir.idempotency_key });
    expect(replay.path).toBe("folder");
    const changed = await tool("sandbox_watch_directory", { path: ".", cursor: initial.next_cursor });
    expect(changed.items).toHaveLength(1);
    const upload = await request.put(root + box + "/files", {
      headers: mutation(), data: { path: "folder/note.txt", content: "approved fixture", encoding: "utf8", expected_sha256: null },
    });
    expect(upload.status(), upload.ok() ? undefined : await upload.text()).toBe(200);
    const hash = (await upload.json()).content_sha256;
    const nonempty = await post(box + "/files/delete", { path: "folder" }, 202);
    await expect.poll(async () => (await get("/operations/" + nonempty.operation_id)).error_code).toBe("SYNC_CONFLICT");
    const conflict = await post(box + "/files/delete", { path: "folder/note.txt", expected_sha256: "0".repeat(64) }, 202);
    await expect.poll(async () => (await get("/operations/" + conflict.operation_id)).error_code).toBe("SYNC_CONFLICT");
    expect((await get(box + "/files?path=folder%2Fnote.txt")).sha256).toBe(hash);
    await post(box + "/files/delete", { path: "../" }, 400);
    await post(box + "/files/mkdir", { path: "other" }, 409, { ...mutation(), "If-Match": '"0"' });
    await expect(page).toHaveURL(new RegExp(box + "$"));
    await expect(page.getByRole("heading", { name: "沙箱详情" })).toBeVisible();
    const button = (name: string) => page.getByRole("button", { name, exact: true });
    await button("读取文件").click();
    await button("folder").click();
    await button("记录目录状态").click();
    await expect(page.getByText("已记录目录状态")).toBeVisible();
    await button("新建目录").click();
    const dialog = page.getByRole("dialog", { name: "创建目录" });
    await dialog.getByLabel("目录名").fill("子目录");
    const mkdirFromDialog = async () => {
      const submitted = page.waitForResponse((r) => r.url().endsWith(box + "/files/mkdir") && r.request().method() === "POST");
      await dialog.getByRole("button", { name: "创建目录" }).click();
      return submitted;
    };
    let receipt = await mkdirFromDialog();
    if (receipt.status() === 409) {
      // The REST and MCP edits above can invalidate the version shown in this tab.
      expect((await receipt.json()).code).toBe("STALE_VERSION");
      await dialog.getByRole("button", { name: "刷新版本" }).click();
      await expect(dialog.getByLabel("目录名")).toHaveValue("子目录");
      receipt = await mkdirFromDialog();
    }
    expect(receipt.status(), receipt.ok() ? undefined : await receipt.text()).toBe(201);
    await expect(button("子目录")).toBeVisible();
    await button("检查变化").click();
    await expect(page.getByText("目录有变化，列表已刷新")).toBeVisible();
    await page.setViewportSize({ width: 390, height: 844 });
    await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
    await button("note.txt").click();
    await expect(page.getByText("approved fixture", { exact: true })).toBeVisible();
    await button("删除文件").click();
    await page.getByRole("dialog", { name: "删除文件" }).getByRole("button", { name: "删除文件" }).click();
    await expect(page.getByText("已删除 folder/note.txt")).toBeVisible({ timeout: 10000 });
    await expect(button("note.txt")).toHaveCount(0);
    await expect(page.getByText("approved fixture", { exact: true })).toHaveCount(0);
    await button("删除空目录").click();
    await page.getByRole("dialog", { name: "删除空目录" }).getByRole("button", { name: "删除空目录" }).click();
    await expect(page.getByText("已删除 folder/子目录")).toBeVisible({ timeout: 10000 });
    await button("上一级").click();
    const remove = { path: "folder", recursive: true, idempotency_key: randomUUID() };
    const deleted = await tool("sandbox_delete_file", remove, "accepted");
    await wait(deleted.operation_id);
    await tool("sandbox_mkdir", { path: "folder", idempotency_key: randomUUID() });
    const duplicate = await post(box + "/files/delete", { path: remove.path, recursive: true }, 202,
      { ...plain, "Idempotency-Key": remove.idempotency_key });
    expect(duplicate.operation_id).toBe(deleted.operation_id);
    expect((await tool("sandbox_list_files", { path: "." })).items).toEqual([expect.objectContaining({ path: "folder" })]);
    const sample = (await tool("sandbox_metrics_get")).items[0];
    expect(sample.source).toBe("guest");
    expect(sample.memory_bytes).toBeGreaterThan(0);
    expect(sample.disk_used_bytes).toBeGreaterThan(0);
    expect(Number.isNaN(Date.parse(sample.observed_at))).toBe(false);
    const command = await post(box + "/exec", {
      executable: "/bin/busybox", args: ["sleep", "38"], working_dir: "/workspace", timeout_seconds: 45,
    }, 202);
    active = command.resource_id;
    await expect.poll(async () => (await tool("sandbox_process_list")).items[0]?.execution_id).toBe(active);
    const guestProcess = (await get(box + "/processes")).items[0];
    expect(guestProcess.pid).toBeGreaterThan(1);
    expect(guestProcess.command).toBeUndefined();
    await button("进程与指标").click();
    await expect(page.getByText("PID " + guestProcess.pid)).toBeVisible();
    await expect(page.getByText("采样来源")).toBeVisible();
    await button("执行日志").click();
    await expect(page.getByText("sandbox.exec").first()).toBeVisible();
    const kill = { pid: guestProcess.pid, signal: "KILL", execution_id: active, idempotency_key: randomUUID() };
    await post(box + "/processes/kill", { pid: 1, signal: "KILL", execution_id: active }, 400);
    await post(box + "/processes/kill", { pid: guestProcess.pid, signal: "KILL", execution_id: "other" }, 404);
    await post(box + "/processes/kill", { pid: guestProcess.pid, signal: "INT", execution_id: active }, 422);
    const accepted = await tool("sandbox_process_kill", kill, "accepted");
    expect(accepted.operation_id).toBe(command.operation_id);
    await expect.poll(async () => (await get("/operations/" + accepted.operation_id)).state, { timeout: 20000 }).toBe("cancelled");
    expect((await get("/executions/" + active)).state).toBe("cancelled");
    const replayKill = await post(box + "/processes/kill", { pid: guestProcess.pid, execution_id: active, signal: "KILL" }, 202,
      { ...plain, "Idempotency-Key": kill.idempotency_key });
    expect(replayKill.operation_id).toBe(command.operation_id);
    active = "";
    await expect(page.getByText("当前没有运行中的 Guest 作业。")).toBeVisible();
    expect((await tool("sandbox_logs_get", { source: "execution" })).items.length).toBeGreaterThan(0);
    const after = await post(box + "/exec", {
      executable: "/bin/busybox", args: ["echo", "job released"], working_dir: "/workspace", timeout_seconds: 5,
    }, 202);
    await wait(after.operation_id);
    expect((await get("/executions/" + after.resource_id)).stdout.trim()).toBe("job released");
  } finally {
    if (active) {
      const result = await request.post(root + "/executions/" + active + "/cancel", { data: {}, headers: mutation() });
      if (result.ok()) {
        const operation = (await result.json()).operation_id;
        await expect.poll(async () => (await get("/operations/" + operation)).state, { timeout: 20000 })
          .toMatch(/^(succeeded|failed|cancelled)$/);
      }
    }
    const released = await request.delete(root + box, { headers: mutation() });
    expect(released.status()).toBe(202);
    await wait((await released.json()).operation_id);
  }
});
