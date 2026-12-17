import { createHash, randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("protect Native Guest transfers from the console and MCP", async ({ page, request }) => {
  const template = process.env.RUNISLE_UI_TEST_NATIVE_TRANSFER_TEMPLATE;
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
  const project = await post("/projects", { name: "Guest transfer acceptance " + randomUUID() }, 201);
  const created = await post("/sandboxes", { project_id: project.project_id, template_id: template }, 202);
  const id = created.resource_id;
  const box = "/sandboxes/" + id;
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
          "io.modelcontextprotocol/clientInfo": { name: "runisle-transfer-acceptance", version: "1.0.0" },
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
    expect(tools).toEqual(expect.arrayContaining(["sandbox_upload_file", "sandbox_download_file"]));
    const name = "transfer-保护.bin";
    const buffer = Buffer.alloc(8 * 1024 * 1024, 0xf7);
    const hash = (content: Buffer) => createHash("sha256").update(content).digest("hex");
    const first = hash(buffer);
    await page.goto(box);
    await page.getByLabel("API Key").fill(token);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    const button = (name: string) => page.getByRole("button", { name, exact: true });
    await button("读取文件").click();
    await button("上传文件").click();
    const dialog = page.getByRole("dialog", { name: "上传文件" });
    const file = dialog.getByLabel("选择本地文件");
    const upload = dialog.getByRole("button", { name: "上传并保存", exact: true });
    await file.setInputFiles({ name, mimeType: "application/octet-stream", buffer: Buffer.alloc(buffer.length + 1) });
    await expect(upload).toBeDisabled();
    await expect(dialog.getByRole("alert")).toContainText("8 MiB");
    await file.setInputFiles({ name, mimeType: "application/octet-stream", buffer });
    await upload.click();
    await expect(dialog).not.toBeVisible({ timeout: 25000 });
    await expect(page.getByRole("link", { name: "上传操作" })).toBeVisible();
    await expect(page.getByText(first, { exact: true })).toBeVisible();
    const exported = await tool("sandbox_download_file", { path: name, max_bytes: buffer.length });
    expect([exported.sha256, exported.size_bytes, exported.content]).toEqual([first, buffer.length, undefined]);
    const link = root + box + "/files/downloads/" + exported.artifact_id;
    expect((await request.get(link, { headers: { Authorization: "Bearer " + outsider } })).status()).toBe(404);
    const download = page.waitForEvent("download");
    await button("下载 " + name).click();
    const saved = await download;
    expect(saved.suggestedFilename()).toBe(name);
    expect(hash(await readFile(await saved.path()))).toBe(first);
    await page.setViewportSize({ width: 390, height: 844 });
    await expect.poll(async () => page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
    const updated = Buffer.from("CAS replacement from Chromium");
    await button("上传文件").click();
    await file.setInputFiles({ name, mimeType: "text/plain", buffer: updated });
    await dialog.getByRole("checkbox", { name: "替换已读取的文件 " + name }).check();
    await expect(dialog.getByText("SHA-256 " + first, { exact: true })).toBeVisible();
    await dialog.getByRole("button", { name: "替换文件", exact: true }).click();
    await expect(dialog).not.toBeVisible({ timeout: 18000 });
    await expect(page.getByText(hash(updated), { exact: true })).toBeVisible();
    const next = (await post("/uploads", { project_id: project.project_id, chunks: [{ sha256: first, size: buffer.length }] }, 201));
    expect(next.missing_chunks).toEqual([]);
    const completed = await post("/uploads/" + next.upload_id + "/complete", {}, 200);
    const target = { path: name, artifact_id: completed.artifact_id, expected_sha256: hash(updated) };
    const key = randomUUID();
    const op = await tool("sandbox_upload_file", { ...target, idempotency_key: key });
    expect(op.state).toBe("succeeded");
    const duplicate = await post(box + "/files/upload", target, 200, { ...plain, "Idempotency-Key": key });
    expect(duplicate.operation_id).toBe(op.operation_id);
    await post(box + "/files/upload", target, 409);
    const verify = await tool("sandbox_download_file", { path: name });
    expect([verify.sha256, verify.size_bytes]).toEqual([first, buffer.length]);
    const command = await post(box + "/exec", { executable: "/bin/busybox", args: ["ln", name, "linked.bin"],
      working_dir: "/workspace", timeout_seconds: 15 }, 202);
    await wait(command.operation_id);
    const denied = await request.get(root + box + "/files?path=linked.bin", { headers: plain });
    expect(denied.status()).toBe(422);
    await post(box + "/files/download", { path: name }, 422);
    console.log("Verified Native 8 MiB upload, download, SHA-256, CAS and hard-link rejection", first);
  } finally {
    const released = await request.delete(root + box, { headers: mutation() });
    expect(released.status()).toBe(202);
    await wait((await released.json()).operation_id);
  }
});
