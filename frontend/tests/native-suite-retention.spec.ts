import { createHash, randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

// Requires a disposable tenant and a dedicated Native host with one free slot.
// The only selected source is the two-file synthetic suite created below.
test("retain a two-file suite, three bindings and execution history across a hard deadline", async ({ request }) => {
  const instance = process.env.RUNISLE_UI_RETENTION_INSTANCE;
  const template = process.env.RUNISLE_UI_RETENTION_TEMPLATE;
  const admin = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  const api = process.env.RUNISLE_UI_API_ORIGIN;
  test.skip(!instance || !template || !admin || !api, "Requires a dedicated Native host and test tenant");
  if (!instance || !template || !admin || !api) return;
  test.setTimeout(120_000);
  const token = JSON.parse(await readFile(admin, "utf8")).token;
  const policy = process.env.RUNISLE_UI_RETENTION_TARGET_POLICY;
  let sent = 0;
  const send = async (method: string, path: string, data?: object, status = 200, version?: number, key?: string) => {
    const headers = { Authorization: "Bearer " + token, "Idempotency-Key": key ?? randomUUID(),
      ...(version === undefined ? {} : { "If-Match": JSON.stringify(String(version)) }) };
    const response = await request.fetch(api + "/api/v1" + path, { method, data, headers, maxRedirects: 0 });
    if (response.status() !== status) {
      const problem = await response.json().catch(() => ({}));
      throw new Error([method, path.split("/")[1], response.status(), problem.error?.code ?? problem.code].join(" "));
    }
    if (Buffer.isBuffer(data)) sent += data.byteLength;
    return status === 204 ? undefined : response.json();
  };
  const get = (path: string) => send("GET", path);
  const wait = async (id: string) => {
    await expect.poll(async () => {
      const op = await get("/operations/" + id);
      if (op.state === "failed" || op.state === "cancelled") throw new Error(op.error_code ?? op.state);
      return op.state;
    }, { timeout: 25_000 }).toBe("succeeded");
  };
  const empty = async () => {
    const host = await send("POST", "/hosts/" + instance + "/probe", {});
    expect([host.capacity.active_guests, host.reserved_guests]).toEqual([0, 0]);
  };
  const destroy = async (id: string) => {
    await wait((await send("DELETE", "/sandboxes/" + id, {}, 202)).operation_id);
    await empty();
  };
  const project = await send("POST", "/projects", { name: "Suite retention", project_kind: "target_only" }, 201);
  const pid = project.project_id;
  const projectPath = "/projects/" + pid;
  const workspace = await send("POST", "/workspaces", { name: "Suite draft", project_id: pid,
    base_revision: project.project_revision_manifest_id }, 201);
  const draft = "/workspaces/" + workspace.workspace_id;
  const lease = await send("POST", draft + "/lease", { ttl_seconds: 120 });
  const writer = { lease_id: lease.lease_id, fencing_epoch: lease.fencing_epoch };
  const names = ["test-a.spec.ts", "test-b.spec.ts"];
  const contents = [Buffer.from("export const a = 1;\n"), Buffer.from("export const b = 2;\n")];
  const publish = async (generation: number, suite?: string) => {
    const before = await get(projectPath);
    const chunks = contents.map((data) => ({ sha256: createHash("sha256").update(data).digest("hex"), size: data.length }));
    const upload = await send("POST", "/uploads", { project_id: pid, chunks }, 201);
    const indices = upload.missing_chunks.map((c: { index: number }) => c.index) as number[];
    expect(indices.map((i) => names[i])).toEqual(generation === 0 ? names : [names[0]]);
    const precedingBytes = sent;
    for (const i of indices) await send("PUT", "/uploads/" + upload.upload_id + "/chunks/" + i, contents[i], 204);
    expect(sent - precedingBytes).toBe(upload.required_upload_bytes);
    const edit = await send("PATCH", draft + "/files", { ...writer, expected_generation: generation, changes: indices.map((i) => ({
      path: names[i], file: { ...chunks[i], mode: 0o644 },
    })) });
    const cp = await send("POST", draft + "/checkpoints", { writer, target_durability: "host_local" }, 201, edit.version);
    expect(cp.durability).toBe("saved_local");
    expect((await get(projectPath)).project_revision_manifest_id).toBe(before.project_revision_manifest_id);
    const registration = { name: "Standalone E2E",
      ...(suite ? { test_suite_id: suite, expected_suite_version: 1 } : {}) };
    const op = await send("POST", projectPath + "/import", { project_kind: "target_only", source_type: "workspace_checkpoint",
      checkpoint_id: cp.checkpoint_id, suite_registration: registration }, 201, before.version);
    const result = (await get("/operations/" + op.operation_id)).result_source_import;
    expect(result.project_id).toBe(pid);
    expect(result.project_revision_manifest_id).not.toBe(before.project_revision_manifest_id);
    const path = projectPath + "/revisions/" + result.project_revision_manifest_id + "/sources/" + result.source_id;
    const source = await get(path);
    expect(source.source_type).toBe("test_suite");
    expect(source.files).toHaveLength(2);
    for (const [i, file] of source.files.entries()) expect(file).toMatchObject({ path: names[i], ...chunks[i] });
    return { ...result, path, source, checkpoint: cp.checkpoint_id };
  };
  const first = await publish(0);
  const initial = sent;
  contents[0] = Buffer.from("export const a = 10;\n");
  const current = await publish(1, first.test_suite_id);
  await send("DELETE", draft + "/lease", writer);
  expect(current.source_id).toBe(first.source_id);
  expect(current.test_suite_revision_id).not.toBe(first.test_suite_revision_id);
  expect(sent - initial).toBe(contents[0].length);
  const total = sent;
  console.log("PE-030 initial_bytes=" + initial + " changed_bytes=" + (sent - initial) + " verified_manifests=2");

  const seed = await send("POST", "/sandboxes", { project_id: pid, template_id: template }, 202);
  try {
    await wait(seed.operation_id);
    await wait((await send("POST", "/sandboxes/" + seed.resource_id + "/image-probe", {}, 202)).operation_id);
  } finally { await destroy(seed.resource_id); }
  const profile = await send("POST", "/environment-profiles", { name: "Pinned suite runner", spec: {
    selection: { mode: "pinned_template", template_revision_id: template },
    runtime_instance_ids: [instance], platform: { os: "linux", architecture: "amd64" },
    tool_requirements: [], required_capabilities: [], secret_refs: [], resource_limits: { vcpu: 1, memory_mb: 192 },
    package_install_policy: "allow_declared", fallback_policy: "none", working_directory: ".",
  } }, 201);
  const bindingPath = projectPath + "/environment-bindings";
  const historyPath = projectPath + "/environment-history";
  const target = policy && (await send("POST", "/test-targets", { project_id: pid, name: "Local staging", spec: {
    kind: "sandbox_service", network_policy_id: policy, allowed_origins: ["http://127.0.0.1:3197"],
    service_component_key: "runner", credential_secret_refs: [], health_path: "/health",
  } }, 201)).target_id;
  const contexts = ["build", "unit_test", "e2e"].map((task) => ({
    scope: { kind: "source", source_id: current.source_id }, task_kind: task,
    role: task === "e2e" ? "test_runner" : "workspace",
    ...(target && task === "e2e" ? { target_id: target } : {}),
  }));
  for (const [version, intent] of contexts.entries()) {
    await send("POST", bindingPath, { ...intent, profile_id: profile.profile_id,
      profile_revision_id: profile.profile_revision_id,
      policy: { selection: "pinned_revision", fallback: "none", revalidate_on_dependency_change: true },
    }, 200, version);
  }
  const bindings = await get(bindingPath);
  expect(bindings.items).toHaveLength(3);
  const open = async (index: number, expire: boolean) => {
    const key = randomUUID();
    const body = { explicit_project_id: pid, resume_mode: "new_from_saved_revision",
      baseline: { test_suite_revision_id: current.test_suite_revision_id }, environment_context: contexts[index],
      environment_request: { mode: "auto" },
      ...(expire ? { lifecycle_policy: { hard_expires_at: new Date(Date.now() + 17_000).toISOString() } } : {}) };
    const result = await send("POST", "/sessions/open", body, 200, undefined, key);
    expect(result.sandbox_id, result.stage + " " + result.required_action).toBeTruthy();
    const box = "/sandboxes/" + result.sandbox_id;
    let stopped = false;
    try {
      await wait(result.operation_id);
      const plan = await get("/environments/plans/" + result.plan_id);
      expect(plan.profile_revision_id).toBe(profile.profile_revision_id);
      expect(plan.selection_origin).toBe("binding");
      expect(plan.environment_context).toEqual(contexts[index]);
      if (target && index === 2) {
        const repeated = await send("POST", "/sessions/open", body, 200, undefined, key);
        expect(repeated).toMatchObject({ session_id: result.session_id, stage: "ready", guest_agent_ready: true, workspace_ready: true,
          image_ready: true, tools_ready: true, plan_id: plan.plan_id, environment_resolution: { status: "resolved" } });
        expect((await get(box + "/network")).mode).toBe("disabled");
        const denied = await send("POST", "/sandboxes", { project_id: pid, plan_id: plan.plan_id }, 409);
        expect(denied.error?.code ?? denied.code).toBe("TEST_RUN_MANAGED");
      }
      expect((await get(box + "/readiness")).workspace_ready).toBe(true);
      for (const [i, name] of names.entries()) {
        const file = await get(box + "/files?path=" + encodeURIComponent(current.source.mount_path + "/" + name));
        expect(file.content).toBe(contents[i].toString("base64"));
      }
      if (expire) {
        const records = (await get(historyPath)).items;
        expect(records).toHaveLength(4);
        await expect.poll(async () => (await get(box)).state, { timeout: 30_000 }).toBe("KILLED");
        stopped = true;
        const receipt = (await get(box + "/readiness")).hard_expiry;
        expect(receipt.reason).toBe("hard_expires_at");
        await wait(receipt.operation_id);
        await empty();
        const kept = (await get(historyPath)).items;
        for (const row of records) expect(kept).toContainEqual(row);
        expect(await get(bindingPath)).toEqual(bindings);
        expect((await get(projectPath)).project_revision_manifest_id).toBe(current.project_revision_manifest_id);
        expect(await get(current.path)).toEqual(current.source);
        expect(await get(first.path)).toEqual(first.source);
        expect((await get(draft)).last_checkpoint_id).toBe(current.checkpoint);
      }
      return result;
    } finally { if (!stopped) await destroy(result.sandbox_id); }
  };
  await open(0, false);
  const expired = await open(2, true);
  const restored = await open(2, false);
  for (const field of ["session_id", "plan_id", "sandbox_id"]) expect(restored[field]).not.toBe(expired[field]);
  expect(restored.workspace_ids[0]).not.toBe(expired.workspace_ids[0]);
  expect(sent - total).toBe(0);
  if (target) {
    const prior = await get("/environments/plans/" + expired.plan_id);
    const fresh = await get("/environments/plans/" + restored.plan_id);
    expect(prior.dependency_fingerprint).toBeTruthy();
    expect(prior.dependency_fingerprint).toEqual(fresh.dependency_fingerprint);
    expect(prior.binding_id).toBeTruthy();
    expect(prior.binding_id).toEqual(fresh.binding_id);
    console.log("PE-019 exact_source_target=true profile_revision_match=true unique_plans=2 new_guest=true upload_bytes=0");
  }
  console.log("PE-041 host_active=0 host_reserved=0 saved_local bindings=3 retained_history=4 sessions=3 restore_upload_bytes=0");
});
