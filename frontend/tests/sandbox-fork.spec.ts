import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("clone a sealed Native work disk with a fresh execution identity", async ({ page, request }) => {
  const template = process.env.RUNISLE_UI_TEST_NATIVE_FORK_TEMPLATE;
  test.skip(!template, "Requires an isolated Native Guest with full snapshots and BusyBox.");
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
  const project = await post("/projects", { name: "Cold clone acceptance " + randomUUID() }, 201);
  const created = await post("/sandboxes", { project_id: project.project_id, template_id: template }, 202);
  const id = created.resource_id;
  const box = "/sandboxes/" + id;
  let childPath = "";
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
          "io.modelcontextprotocol/clientInfo": { name: "runisle-fork-acceptance", version: "1.0.0" },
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
    const command = async (source: string, script: string) => {
      const op = await post(source + "/exec", { executable: "/bin/busybox", args: ["sh", "-ec", script],
        working_dir: "/workspace", timeout_seconds: 10 }, 202);
      await wait(op.operation_id);
      const result = await get("/executions/" + op.resource_id);
      expect(result.exit_code).toEqual(0);
      return result.stdout;
    };
    const tools = (await mcp("tools/list", {})).tools.map((t: { name: string }) => t.name);
    expect(tools).toContain("sandbox_fork");
    const disk = "sealed parent\n";
    const put = await request.put(root + box + "/files", {
      headers: mutation(), data: { path: "parent.txt", encoding: "utf8", content: disk, expected_sha256: null },
    });
    expect(put.status()).toBe(200);
    await command(box, "printf 'only parent' > /tmp/private-memory");
    await post(box + "/fork", {}, 409);
    const capture = await post(box + "/snapshot", { kind: "vm_full", name: "Frozen disk" }, 202);
    await wait(capture.operation_id);
    const parent = await get(box);
    const readiness = await get(box + "/readiness");
    expect(parent.state).toBe("PAUSED");
    expect(readiness.fork_snapshot_id).toBeTruthy();
    const outsiderRequest = await request.post(root + box + "/fork", {
      data: {}, headers: { ...mutation(), Authorization: `Bearer ${outsider}` },
    });
    expect(outsiderRequest.status()).toBe(404);
    await page.goto(box);
    await page.getByLabel("API Key").fill(token);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    await page.getByRole("button", { name: "克隆工作盘" }).click();
    const modal = page.getByRole("dialog", { name: "冷启动新沙箱" });
    await expect(modal).toContainText("不继承内存和运行中的进程");
    const name = "UI cold clone " + randomUUID();
    await modal.getByLabel("新沙箱名称").fill(name);
    const captureReply = page.waitForResponse((r) => r.url().endsWith(box + "/fork") && r.request().method() === "POST");
    await modal.getByRole("button", { name: "冷启动新沙箱" }).click();
    const reply = await captureReply;
    expect(reply.status()).toBe(202);
    const child = await reply.json();
    childPath = "/sandboxes/" + child.resource_id;
    expect(reply.headers()["runisle-fork-mode"]).toBe("cold-disk");
    expect(child.resource_id).not.toBe(id);
    const replay = await mcp("tools/call", { name: "sandbox_fork", arguments: {
      sandbox_id: id, snapshot_id: readiness.fork_snapshot_id, name, expected_version: parent.version,
      idempotency_key: reply.request().headers()["idempotency-key"],
    } });
    expect(replay.structuredContent.warnings[0]).toContain("cold-disk");
    expect(replay.structuredContent.data.operation_id).toBe(child.operation_id);
    await wait(child.operation_id);
    await expect(page).toHaveURL(new RegExp(childPath + "$"));
    await expect(page.getByText(name, { exact: true })).toBeVisible();
    const clone = await get(childPath);
    const childReady = await get(childPath + "/readiness");
    expect(childReady.incarnation_id).not.toBe(readiness.incarnation_id);
    expect(clone.provider_sandbox_id).not.toBe(parent.provider_sandbox_id);
    expect(clone.project_id).toEqual(parent.project_id);
    expect(clone.template_revision_id).toEqual(parent.template_revision_id);
    expect(Date.parse(clone.hard_expires_at)).toBeLessThanOrEqual(Date.parse(parent.hard_expires_at));
    expect(await command(childPath, "test ! -e /tmp/private-memory; cat parent.txt; printf 'child' > parent.txt")).toEqual(disk);
    expect((await get(box)).version).toEqual(parent.version);
    const resume = await post(box + "/resume", { mode: "resident" }, 202);
    await wait(resume.operation_id);
    expect(await command(box, "cat /tmp/private-memory; cat parent.txt")).toEqual("only parent" + disk);
    expect(await command(childPath, "cat parent.txt")).toEqual("child");
    await post(box + "/fork", { snapshot_id: readiness.fork_snapshot_id }, 409);
    const latest = await get(childPath);
    const deadline = new Date(Date.now() + 2500).toISOString();
    const schedule = await request.patch(root + childPath + "/lifecycle-policy", {
      headers: { ...mutation(), "If-Match": JSON.stringify(String(latest.version)) },
      data: { policy: { delete_at: deadline } },
    });
    expect(schedule.status(), schedule.ok() ? undefined : await schedule.text()).toBe(200);
    await expect.poll(async () => (await get(childPath)).state, { timeout: 12_000 }).toBe("DELETED");
    const after = await get(childPath + "/readiness");
    expect(after.guest_agent_ready).toBe(false);
    expect(after.hard_expiry.reason).toBe("delete_at");
    expect(after.hard_expiry.state).toBe("DELETED");
    await wait(after.hard_expiry.operation_id);
    childPath = "";
    expect(await command(box, "cat parent.txt")).toEqual(disk);
    console.log("Verified Native cold clone, independent memory and disk, stable parent, REST/MCP replay, scheduled child deletion and parent readback");
  } finally {
    for (const path of [childPath, box].filter(Boolean)) {
      const released = await request.delete(root + path, { headers: mutation() });
      expect(released.status()).toBe(202);
      await wait((await released.json()).operation_id);
    }
  }
});
