import { createHash, randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { join } from "node:path";
import { expect, test } from "@playwright/test";

test("debug Go and Python inside the Native Guest", async ({ page, request }) => {
  const template = process.env.RUNISLE_UI_TEST_NATIVE_DEBUG_TEMPLATE;
  const fixture = process.env.RUNISLE_UI_TEST_NATIVE_DEBUG_FIXTURE;
  test.skip(!template || !fixture, "Requires a Native Guest image with Delve and debugpy.");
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
  const project = await post("/projects", { name: "DAP acceptance " + randomUUID() }, 201);
  const files = await Promise.all(["main.go", "program.py", "test-bin"].map(async (path) => {
    const bytes = await readFile(join(fixture!, path));
    return { path, bytes, object: { sha256: createHash("sha256").update(bytes).digest("hex"), size: bytes.length } };
  }));
  const upload = await post("/uploads", { project_id: project.project_id, chunks: files.map((entry) => entry.object) }, 201);
  for (const [index, entry] of files.entries()) {
    const response = await request.put(root + "/uploads/" + upload.upload_id + "/chunks/" + index, {
      headers: mutation(), data: entry.bytes,
    });
    expect(response.status()).toBe(204);
  }
  const sync = await post(`/projects/${project.project_id}/sync`, {
    source_type: "directory", name: "Debugger fixtures", mount_path: ".", base_revision_id: project.project_revision_manifest_id,
    changes: files.map((entry) => ({ path: entry.path, file: { ...entry.object,
      mode: entry.path === "test-bin" ? 0o755 : 0o644, chunks: [entry.object] } })),
  }, 201, { ...mutation(), "If-Match": `"${project.version}"` });
  const workspace = await post("/workspaces", {
    project_id: project.project_id, base_revision: sync.project_revision_manifest_id, name: "Debug workspace",
  }, 201);
  const created = await post("/sandboxes", { project_id: project.project_id, template_id: template,
    workspace_ids: [workspace.workspace_id] }, 202);
  const box = "/sandboxes/" + created.resource_id;
  let active = "";
  try {
    await wait(created.operation_id);
    const readiness = await get(box + "/readiness");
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
          "io.modelcontextprotocol/clientInfo": { name: "runisle-dap-acceptance", version: "1.0.0" },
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
    const tools = await mcp("tools/list", {});
    expect(tools.tools.map((tool: { name: string }) => tool.name)).toEqual(
      expect.arrayContaining(["debug_session_start", "debug_session_get", "debug_session_action", "debug_session_stop"]));
    expect(readiness.supported_debug_adapters).toEqual(expect.arrayContaining(["delve", "debugpy"]));
    const link = await post(box + "/exec", { executable: "/bin/busybox", args: ["ln", "-s", "program.py", "linked.py"],
      working_dir: "/workspace", timeout_seconds: 5 }, 202);
    await wait(link.operation_id);
    const refusedHeaders = mutation();
    for (let attempt = 0; attempt < 2; ++attempt) {
      const refused = await post(box + "/debug-sessions", {
        workspace_id: workspace.workspace_id, adapter: "debugpy", program: "linked.py", working_dir: ".",
      }, 422, refusedHeaders);
      expect(refused.code).toBe("INVALID_DEBUG_PATH");
    }

    await page.goto(box);
    await page.getByLabel("API Key").fill(token);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    let stepped = false;
    let staleVariableQueries = 0;
    page.on("response", (response) => {
      if (active && response.url().endsWith(active + "/actions") && response.ok()) stepped = true;
    });
    page.on("request", (request) => {
      if (stepped && active && request.url().includes(active + "?") && request.url().includes("include_variables=true")) {
        staleVariableQueries++;
      }
    });
    for (const input of [{ adapter: "delve", program: "test-bin", line: 5, source: "main.go" },
      { adapter: "debugpy", program: "program.py", line: 3, source: "program.py" },
      { adapter: "debugpy", program: "program.py", line: 3, source: "program.py", external: true }]) {
      await page.getByRole("button", { name: "启动调试", exact: true }).click();
      const dialog = page.getByRole("dialog", { name: "启动 Guest 调试" });
      await dialog.getByLabel("调试适配器").selectOption(input.adapter);
      await dialog.getByLabel("程序相对路径").fill(input.program);
      await dialog.getByLabel("断点（每行相对路径:行号）").fill(input.source + ":" + input.line);
      const accepted = page.waitForResponse((event) => event.url().endsWith(box + "/debug-sessions") && event.request().method() === "POST");
      await dialog.getByRole("button", { name: "启动 Guest 调试", exact: true }).click();
      const opened = await accepted;
      expect(opened.status(), input.adapter + " " + (opened.ok() ? "" : await opened.text())).toBe(201);
      active = "/debug-sessions/" + (await opened.json()).debug_session_id;
      expect((await request.get(root + active, { headers: { Authorization: `Bearer ${outsider}` } })).status()).toBe(404);
      const rejected = await post(active + "/actions", { action: "evaluate" }, 400);
      expect(rejected.code).toBe("INVALID_ARGUMENT");
      await expect.poll(async () => (await get(active)).state, { timeout: 6000 }).toBe("paused");
      if ((await get(active)).last_event !== "breakpoint") {
        await page.getByRole("button", { name: "继续执行", exact: true }).click();
      }
      await expect.poll(async () => (await get(active)).last_event, { timeout: 8_000 }).toBe("breakpoint");
      await expect(page.getByText(input.source + ":" + input.line, { exact: true })).toBeVisible();
      const firstFrame = page.getByRole("list", { name: "调用栈" }).getByRole("listitem").first();
      await firstFrame.getByRole("button", { name: "查看局部变量" }).click();
      await expect(page.getByRole("list", { name: "局部变量" })).toContainText("answer = 27");
      const authorized = await mcp("tools/call", { name: "debug_session_get", arguments: {
        debug_session_id: active.split("/").at(-1), include_variables: true,
      }});
      expect(authorized.structuredContent.status).toBe("ok");
      expect(authorized.structuredContent.data.variables).toEqual(expect.arrayContaining([
        expect.objectContaining({ name: "answer", value: "27" }),
      ]));
      stepped = false;
      staleVariableQueries = 0;
      if (input.external) {
        const next = await mcp("tools/call", { name: "debug_session_action", arguments: {
          debug_session_id: active.split("/").at(-1), action: "next", idempotency_key: randomUUID(),
        }});
        expect(next.structuredContent.status).toBe("ok");
      } else {
        await page.getByRole("button", { name: "单步跳过" }).click();
      }
      await expect.poll(async () => (await get(active)).last_event).toBe("step");
      await expect(page.getByText(input.source + ":" + (input.line + 1), { exact: true })).toBeVisible();
      await expect(page.getByRole("list", { name: "局部变量" })).toHaveCount(0);
      expect(staleVariableQueries).toBe(0);
      await page.getByRole("button", { name: "停止调试", exact: true }).click();
      const stopped = page.waitForResponse((event) => event.url().endsWith(active) && event.request().method() === "DELETE");
      await page.getByRole("dialog", { name: "停止调试" }).getByRole("button", { name: "停止调试", exact: true }).click();
      const stop = await stopped;
      expect(stop.status(), stop.ok() ? undefined : await stop.text()).toBe(202);
      const stopOperation = (await stop.json()).operation_id;
      await wait(stopOperation);
      await expect.poll(async () => (await get(active)).state, { timeout: 10_000 }).toBe("stopped");
      const duplicate = await request.delete(root + active, { headers: mutation() });
      expect(duplicate.status()).toBe(202);
      expect((await duplicate.json()).operation_id).toBe(stopOperation);
      active = "";
      const after = await post(box + "/exec", { executable: "/bin/busybox", args: ["echo", "debug process released"],
        working_dir: "/workspace", timeout_seconds: 5 }, 202);
      await wait(after.operation_id);
      const output = await get("/executions/" + after.resource_id);
      expect(output.stdout.trim()).toBe("debug process released");
    }
  } finally {
    if (active) {
      await request.delete(root + active, { headers: mutation() });
    }
    const released = await request.delete(root + box, { headers: mutation() });
    if (released.status() === 202) await wait((await released.json()).operation_id);
  }
});
