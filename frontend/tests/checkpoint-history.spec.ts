import { expect, test } from "@playwright/test";
import { createHash, randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";

test("restore an older checkpoint, preserve conflicts and merge independent changes", async ({ page, request }) => {
  const admin = JSON.parse(await readFile(process.env.RUNISLE_UI_TEST_ADMIN_FILE!, "utf8")).token;
  const headers = { Authorization: "Bearer " + admin };
  async function change(method: string, path: string, data: object, version?: number) {
    const response = await request.fetch("/api/v1" + path, {
      method, data, headers: { ...headers, "Idempotency-Key": randomUUID(),
        ...(version === undefined ? {} : { "If-Match": JSON.stringify(String(version)) }) },
    });
    expect(response.ok(), method + " " + path).toBe(true);
    return response.status() === 204 ? undefined : response.json();
  }
  async function read(path: string) {
    const response = await request.get("/api/v1" + path, { headers });
    expect(response.ok()).toBe(true);
    return response.json();
  }
  const project = await change("POST", "/projects", { name: "Checkpoint history " + randomUUID(), project_kind: "target_only" });
  const ws = await change("POST", "/workspaces", { project_id: project.project_id, base_revision: project.project_revision_manifest_id, name: "History source" });
  const path = "/workspaces/" + ws.workspace_id;
  async function checkpoint(content: string, workspacePath = path, filename = "state.txt") {
    const bytes = Buffer.from(content);
    const object = { size: bytes.length, sha256: createHash("sha256").update(bytes).digest("hex") };
    const upload = await change("POST", "/uploads", { project_id: project.project_id, chunks: [object] });
    await change("PUT", "/uploads/" + upload.upload_id + "/chunks/0", bytes);
    const lease = await change("POST", workspacePath + "/lease", { ttl_seconds: 120 });
    const writer = { lease_id: lease.lease_id, fencing_epoch: lease.fencing_epoch };
    const current = await read(workspacePath);
    await change("PATCH", workspacePath + "/files", { ...writer, expected_generation: current.current_generation,
      changes: [{ path: filename, file: { ...object, chunks: [object], mode: 0o644 } }] });
    await change("DELETE", workspacePath + "/lease", writer);
    return { saved: await change("POST", workspacePath + "/checkpoints", { target_durability: "host_local" }, (await read(workspacePath)).version),
      digest: object.sha256 };
  }
  const older = await checkpoint("first generation\n");
  const latest = await checkpoint("second generation\n");
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/snapshots");
  await page.getByLabel("API Key").fill(admin);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page.getByLabel("保存类型")).toHaveValue("sandboxes");
  await page.getByLabel("保存类型").selectOption("workspaces");
  await page.getByRole("combobox", { name: "资源", exact: true }).selectOption(ws.workspace_id);
  const savedRecords = page.getByRole("list", { name: "保存记录" });
  await expect(savedRecords.getByRole("listitem")).toHaveCount(2);
  await expect(savedRecords).toContainText(older.saved.checkpoint_id);
  await expect(savedRecords).toContainText(latest.saved.checkpoint_id);
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);
  await page.getByRole("link", { name: "打开工作副本" }).click();
  const verify = page.getByRole("button", { name: "校验所选检查点" });
  await verify.click();
  await expect(page.getByText("检查点内容校验通过")).toBeVisible();
  await expect(page.getByText(latest.saved.manifest_digest, { exact: true })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);
  await page.getByRole("button", { name: "保存历史" }).click();
  const entries = page.getByRole("list", { name: "保存历史" }).getByRole("listitem");
  await expect(entries).toHaveCount(2);
  await expect(entries.nth(0)).toContainText(latest.saved.checkpoint_id);
  await entries.filter({ hasText: older.saved.checkpoint_id }).getByRole("button", { name: "选择检查点" }).click();
  await expect(page.getByText("选中的检查点", { exact: true })).toBeVisible();
  await expect(page.getByText("检查点内容校验通过")).toHaveCount(0);
  await verify.click();
  await expect(page.getByText("检查点内容校验通过")).toBeVisible();
  await expect(page.getByText(older.saved.manifest_digest, { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "从检查点恢复" }).click();
  const dialog = page.getByRole("dialog", { name: "恢复为新工作副本" });
  await expect(dialog).toContainText(older.saved.checkpoint_id);
  await dialog.getByLabel("新工作副本名称").fill("Restored generation one");
  await dialog.getByRole("button", { name: "恢复为新工作副本" }).click();
  await expect(page.getByRole("heading", { name: "Restored generation one" })).toBeVisible();
  await expect(page.getByRole("table", { name: "文件清单" })).toContainText(older.digest);
  const restoredPath = new URL(page.url()).pathname;
  expect(restoredPath).not.toBe(path);
  const restored = await read(restoredPath);
  const tar = await request.post("/api/v1" + restoredPath + "/exports", { headers: { ...headers, "Idempotency-Key": randomUUID() },
    data: { checkpoint_id: restored.last_checkpoint_id, format: "tar" } });
  expect(tar.ok()).toBe(true);
  expect((await tar.body()).includes(Buffer.from("first generation\n"))).toBe(true);
  expect((await read(path)).last_checkpoint_id).toBe(latest.saved.checkpoint_id);
  expect((await read(path + "/files")).files[0].sha256).toBe(latest.digest);

  await page.getByLabel("源工作副本 ID").fill(ws.workspace_id);
  await page.getByRole("button", { name: "预览合并" }).click();
  await expect(page.getByRole("list", { name: "文件冲突" })).toContainText("state.txt");
  await expect(page.getByRole("button", { name: "应用合并" })).toBeDisabled();
  expect((await read(restoredPath + "/files")).files[0].sha256).toBe(older.digest);

  const target = await change("POST", "/workspaces", {
    project_id: project.project_id, base_revision: project.project_revision_manifest_id, name: "Merge target",
  });
  const targetPath = "/workspaces/" + target.workspace_id;
  const independent = await checkpoint("separate target file\n", targetPath, "target.txt");
  await page.getByRole("link", { name: "全部工作副本" }).click();
  await page.getByRole("link", { name: "Merge target", exact: true }).click();
  await page.getByLabel("源工作副本 ID").fill(restored.workspace_id);
  await page.getByRole("button", { name: "预览合并" }).click();
  await expect(page.getByRole("list", { name: "文件变更" })).toContainText("state.txt");
  expect((await read(targetPath + "/files")).files).toHaveLength(1);
  await page.getByRole("button", { name: "应用合并" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "合并到当前工作副本" }).click();
  await expect(page.getByRole("link", { name: "查看合并操作" })).toBeVisible();
  await expect(page.getByRole("table", { name: "文件清单" })).toContainText(older.digest);
  expect((await read(targetPath)).current_generation).toBe(independent.saved.checkpoint_generation + 1);
  expect((await read(targetPath + "/files")).files.map((f: { sha256: string }) => f.sha256).sort()).toEqual([older.digest, independent.digest].sort());
  expect((await read(restoredPath)).last_checkpoint_id).toBe(restored.last_checkpoint_id);
});

test("revocation removes the verified storage reference and selected checkpoint", async ({ page, request }) => {
  const admin: string = JSON.parse(await readFile(process.env.RUNISLE_UI_TEST_ADMIN_FILE!, "utf8")).token;
  const headers = (version?: number) => ({ Authorization: "Bearer " + admin, "Idempotency-Key": randomUUID(),
    ...(version === undefined ? {} : { "If-Match": JSON.stringify(String(version)) }) });
  const create = async (path: string, data: object, version?: number) => {
    const response = await request.post("/api/v1" + path, { headers: headers(version), data });
    expect(response.status(), path).toBe(201);
    return response.json();
  };
  const user = await create("/users", { name: randomUUID(), role: "admin" });
  const key = await create("/api-keys", { name: randomUUID(), user_id: user.user_id, expires_at: new Date(Date.now() + 120_000).toISOString() });
  const project = await create("/projects", { name: "Storage access " + randomUUID() });
  const workspace = await create("/workspaces", { project_id: project.project_id, base_revision: project.project_revision_manifest_id, name: randomUUID() });
  const path = "/workspaces/" + workspace.workspace_id;
  const checkpoint = await create(path + "/checkpoints", { target_durability: "host_local" }, workspace.version);
  const metadata = await request.get("/api/v1" + path + "/storage", { headers: headers() });
  expect(metadata.ok()).toBe(true);
  const { storage_ref } = await metadata.json();
  await page.goto(path);
  await page.getByLabel("API Key").fill(key.token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await page.getByRole("button", { name: "校验所选检查点" }).click();
  await expect(page.getByText(storage_ref, { exact: true })).toBeVisible();
  await expect(page.getByText(checkpoint.manifest_digest, { exact: true })).toBeVisible();
  const revoke = await request.patch("/api/v1/users/" + user.user_id + "/membership", { headers: headers(user.version), data: { role: "member" } });
  expect(revoke.status()).toBe(200);
  await expect(page.getByRole("alert").first()).toContainText("NOT_FOUND", { timeout: 12_000 });
  await expect(page.getByText(workspace.name, { exact: true })).toHaveCount(0, { timeout: 8_000 });
  await expect(page.getByText(storage_ref, { exact: true })).toHaveCount(0);
  await expect(page.getByText(checkpoint.manifest_digest, { exact: true })).toHaveCount(0);
  await expect(page.getByText(checkpoint.checkpoint_id, { exact: true })).toHaveCount(0);
  await expect(page.getByRole("button", { name: "校验所选检查点" })).toHaveCount(0);
  await expect(page.getByText(project.name, { exact: true })).toHaveCount(0, { timeout: 8_000 });
});
