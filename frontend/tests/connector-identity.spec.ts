import { randomUUID } from "node:crypto";
import { execFile } from "node:child_process";
import { readFile, mkdir, mkdtemp, rename, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { promisify } from "node:util";
import { expect, test } from "@playwright/test";

test("register a local Connector, resolve after rename, revoke from the project and retain content", async ({ page, request }) => {
  const template = process.env.RUNISLE_UI_CONNECTOR_TEMPLATE;
  const instance = process.env.RUNISLE_UI_CONNECTOR_INSTANCE;
  if (template && instance) test.setTimeout(110_000);
  const binary = process.env.RUNISLE_UI_CONNECTOR;
  const api = process.env.RUNISLE_UI_API_ORIGIN;
  const admin = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  test.skip(!binary || !api || !admin, "Requires isolated Connector CLI and API");
  if (!binary || !api || !admin) return;
  const token = JSON.parse(await readFile(admin, "utf8")).token;
  const headers = { Authorization: "Bearer " + token, "Idempotency-Key": "connector-ui-" + Date.now() };
  const project = await (await request.post("/api/v1/projects", { headers, data: { name: "Connector demo", project_kind: "directory" } })).json();
  const path = "/projects/" + project.project_id;
  const base = await mkdtemp(join(tmpdir(), "connector-"));
  const approved = join(base, "allowed"), state = join(base, "state");
  let root = join(approved, "demo");
  async function cli(action: string, ...args: string[]) {
    const options = action === "sync" ? [] : ["--authorized-root", approved, "--state-dir", state];
    const { stdout } = await promisify(execFile)(binary!, [action, "--root", root, ...options, ...args], {
      env: { RUNISLE_CONNECTOR_API_URL: api, RUNISLE_CONNECTOR_API_KEY: token },
    }).catch((e) => {
      // execFile's default rejection contains the complete command and private directory arguments.
      const code = String(e.stderr ?? "").match(/\b[A-Z]+_[A-Z_]+\b/)?.[0] ?? "UNEXPECTED";
      throw new Error("Connector " + action + " failed with " + code);
    });
    for (const field of ["workspace_token", "local_repository_token", "seed", root, state]) {
      expect(stdout.includes(field)).toBe(false);
    }
    return JSON.parse(stdout);
  }
  try {
    await mkdir(root, { recursive: true, mode: 0o700 });
    await mkdir(state, { mode: 0o700 });
    await writeFile(join(root, "marker"), "sample");
    const result = await cli("sync", "--project", project.project_id);
    const registration = await cli("register", "--project", project.project_id, "--source", result.source_id, "--base", result.project_revision_manifest_id);
    let current = result.project_revision_manifest_id;
    const send = async (action: string, target: string, data?: object, status = 200, version?: number) => {
      const response = await request.fetch("/api/v1" + target, {
        method: action, data, headers: { ...headers, "Idempotency-Key": randomUUID(),
          ...(version !== undefined ? { "If-Match": JSON.stringify(String(version)) } : {}) },
      });
      if (response.status() !== status) {
        const code = (await response.json().catch(() => ({}))).error?.code;
        throw new Error(action + " " + target.split("/")[1] + " " + response.status() + " " + (code ?? ""));
      }
      return response.json();
    };
    const wait = async (operation: string) => {
      await expect.poll(async () => {
        const op = await send("GET", "/operations/" + operation);
        if (op.state === "failed") throw new Error(op.error_code);
        return op.state;
      }, { timeout: 32_000 }).toBe("succeeded");
    };
    const destroy = async (id: string) => {
      await wait((await send("DELETE", "/sandboxes/" + id, {}, 202)).operation_id);
      // A single-slot host may still show the previous heartbeat until the next observation.
      const released = await send("POST", "/hosts/" + instance + "/probe", {});
      expect(released.capacity.active_guests).toBe(0);
      expect(released.reserved_guests).toBe(0);
    };
    const probeAndPin = async () => {
      const seed = await send("POST", "/sandboxes", { project_id: project.project_id, template_id: template }, 202);
      try {
        await wait(seed.operation_id);
        await wait((await send("POST", "/sandboxes/" + seed.resource_id + "/image-probe", {}, 202)).operation_id);
      } finally { await destroy(seed.resource_id); }
      const profile = await send("POST", "/environment-profiles", { name: "Connector build", spec: {
        selection: { mode: "pinned_template", template_revision_id: template },
        runtime_instance_ids: [instance], platform: { os: "linux", architecture: "amd64" },
        tool_requirements: [], required_capabilities: [], secret_refs: [], resource_limits: { vcpu: 1, memory_mb: 192 },
        package_install_policy: "allow_declared", fallback_policy: "none", working_directory: ".",
      } }, 201);
      await send("POST", path + "/environment-bindings", {
        scope: { kind: "project" }, task_kind: "build", role: "workspace", profile_id: profile.profile_id,
        profile_revision_id: profile.profile_revision_id,
        policy: { selection: "pinned_revision", fallback: "none", revalidate_on_dependency_change: true },
      }, 200, 0);
      return profile.profile_revision_id as string;
    };
    const open = async (profile: string, checkpoint?: string) => {
      const args = ["--request-id", randomUUID(), ...(checkpoint ? ["--checkpoint", checkpoint] : ["--base", current])];
      const session = await cli("open", ...args);
      expect(session.sandbox_id, session.stage + " " + session.required_action).toBeTruthy();
      const resource = "/sandboxes/" + session.sandbox_id;
      try {
        await wait(session.operation_id);
        const ready = await cli("open", ...args);
        expect(ready.session_id).toBe(session.session_id);
        expect(ready.stage).toBe("ready");
        expect(ready.resolution.selected_project_id).toBe(project.project_id);
        expect(ready.remote_check_status).toBe("not_checked");
        expect(ready.environment_resolution.status).toBe("resolved");
        expect([ready.image_ready, ready.guest_agent_ready, ready.workspace_ready, ready.tools_ready]).toEqual([true, true, true, true]);
        const plan = await send("GET", "/environments/plans/" + ready.plan_id);
        expect(plan.profile_revision_id).toBe(profile);
        expect(plan.selection_origin).toBe("binding");
        const marker = await send("GET", resource + "/files?path=marker");
        expect(marker.encoding).toBe("base64");
        expect(marker.content).toBe(Buffer.from("sample").toString("base64"));
        const ws = await send("GET", "/workspaces/" + ready.workspace_ids[0]);
        expect(ws.last_checkpoint_id).toBeTruthy();
        return { session: ready.session_id, workspace: ws.workspace_id, checkpoint: ws.last_checkpoint_id as string };
      } finally { await destroy(session.sandbox_id); }
    };
    const profile = template && instance ? await probeAndPin() : undefined;
    const initial = profile ? await open(profile) : undefined;
    await rename(root, join(approved, "renamed"));
    root = join(approved, "renamed");
    const selected = await cli("resolve");
    expect(selected.selected_project_id).toBe(project.project_id);
    expect(selected.remote_check_status).toBe("not_checked");
    const unchanged = await cli("sync-local", "--base", current);
    expect(unchanged.uploaded_bytes).toBe(0);
    expect(unchanged.unchanged).toBe(true);
    expect(unchanged.project_revision_manifest_id).toBe(current);
    if (initial && profile) {
      const restored = await open(profile, initial.checkpoint);
      expect(restored.workspace).not.toBe(initial.workspace);
      expect(restored.session).not.toBe(initial.session);
    }
    await writeFile(join(root, "marker"), "new");
    const changed = await cli("sync-local", "--base", current);
    expect(changed.uploaded_bytes).toBe(3);
    expect(changed.project_revision_manifest_id).not.toBe(current);
    current = changed.project_revision_manifest_id;
    console.log("connector_session native=" + !!initial + " bytes=" + [result.uploaded_bytes, unchanged.uploaded_bytes, changed.uploaded_bytes].join(","));
    await page.goto(path);
    await page.getByLabel("API Key").fill(token);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    const row = page.getByRole("listitem").filter({ hasText: registration.identity_id });
    await expect(row).toContainText(registration.connector_instance_id);
    await page.getByText("授权本地 Connector", { exact: true }).click();
    await expect(page.getByText(/runisle-connector register/)).toBeVisible();
    await page.setViewportSize({ width: 390, height: 844 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
    await row.getByRole("button", { name: "撤销身份" }).click();
    const dialog = page.getByRole("dialog");
    await expect(dialog).toContainText("永久失效");
    await dialog.getByRole("button", { name: "撤销项目身份" }).click();
    await expect(row.getByRole("button", { name: "撤销身份" })).toHaveCount(0);
    const denied = await cli("resolve").then(() => false, (e) => e.message.includes("LOCAL_SOURCE_UNAVAILABLE"));
    expect(denied).toBe(true);
    expect((await (await request.get("/api/v1" + path, { headers })).json()).project_revision_manifest_id).toBe(current);
  } finally {
    await rm(base, { recursive: true, force: true });
  }
});
