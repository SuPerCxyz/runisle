import { createHash, randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("knowledge preserves private checkpoint scope and drops a revoked citation", async ({ page, request }) => {
  const file = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  if (!file) throw new Error("Use a dedicated console tenant.");
  const admin: string = JSON.parse(await readFile(file, "utf8")).token;
  const auth = (credential: string, version?: number) => ({ Authorization: "Bearer " + credential, "Idempotency-Key": randomUUID(),
    ...(version === undefined ? {} : { "If-Match": JSON.stringify(String(version)) }) });
  const post = async (path: string, data: object, status = 201, token = admin, version?: number) => {
    const response = await request.post("/api/v1" + path, { headers: auth(token, version), data });
    expect(response.status(), path).toBe(status);
    return response.json();
  };
  const user = await post("/users", { name: randomUUID(), role: "admin" });
  const key = await post("/api-keys", { user_id: user.user_id, name: randomUUID(), expires_at: new Date(Date.now() + 120_000).toISOString() });
  const title = "Knowledge privacy " + randomUUID();
  const project = await post("/projects", { name: title });
  const target = "/projects/" + project.project_id;
  const bytes = Buffer.from("# Private checkpoint example\nCheckpointSearchMarker");
  const chunk = { sha256: createHash("sha256").update(bytes).digest("hex"), size: bytes.length };
  const upload = await post("/uploads", { project_id: project.project_id, chunks: [chunk] });
  expect((await request.put("/api/v1/uploads/" + upload.upload_id + "/chunks/0", { headers: auth(admin), data: bytes })).status()).toBe(204);
  const snapshot = await post(target + "/sync", { source_type: "directory", name: "source", mount_path: ".",
    base_revision_id: project.project_revision_manifest_id, changes: [{ path: "guide.md", file: { ...chunk, mode: 0o644 } }],
  }, 201, admin, project.version);
  const revision = snapshot.project_revision_manifest_id;
  const session = await post("/sessions/open", { explicit_project_id: project.project_id, resume_mode: "new_from_saved_revision",
    baseline: { project_revision_manifest_id: revision } }, 200, key.token);
  const task = await post("/agent-tasks", { project_id: project.project_id, session_id: session.session_id,
    goal: "PrivateTaskCitation", base_revision: revision }, 201, key.token);
  const open = async (path: string) => {
    await page.goto(path);
    await page.getByLabel("API Key").fill(key.token);
    await page.getByRole("button", { name: "登录", exact: true }).click();
  };
  const search = async (term: string) => {
    await page.getByLabel("文件名或关键词").fill(term);
    await page.getByRole("button", { name: "搜索", exact: true }).click();
  };
  await open("/workspaces/" + task.workspace_ids[0]);
  await page.getByRole("button", { name: "索引检查点" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "构建检查点索引" }).click();
  await expect(page.getByText("个人检查点", { exact: false }).first()).toBeVisible();
  await search("CheckpointSearchMarker");
  await page.getByRole("button", { name: /^guide\.md/ }).first().click();
  await expect(page.getByRole("link", { name: "打开工作副本" })).toHaveAttribute("href", "/workspaces/" + task.workspace_ids[0]);
  await expect(page.getByText(task.checkpoint_ids[0], { exact: true }).first()).toBeVisible();
  await page.getByRole("button", { name: "切回当前版本" }).click();
  await search("CheckpointSearchMarker");
  await expect(page.getByText("此版本没有匹配条目。")).toBeVisible();
  await page.getByRole("button", { name: "构建索引", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "构建版本索引" });
  await dialog.getByLabel("个人任务与测试记录").check();
  await dialog.getByRole("button", { name: "构建版本索引" }).click();
  await expect(page.getByText("索引已保存", { exact: true })).toBeVisible();
  await search("PrivateTaskCitation");
  await page.getByRole("button", { name: /^task_record\// }).click();
  await expect(page.getByRole("link", { name: "查看原任务" })).toHaveAttribute("href", "/agent-tasks/" + task.task_id);
  await expect(page.getByRole("button", { name: "打开来源清单" })).toHaveCount(0);
  await page.setViewportSize({ width: 390, height: 844 });
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);
  const listed = await request.get("/api/v1" + target + "/knowledge/indexes", { headers: auth(admin) });
  expect(listed.status()).toBe(200);
  expect((await listed.json()).items).toEqual([]);
  const revoke = await request.patch("/api/v1/users/" + user.user_id + "/membership", {
    headers: auth(admin, user.version), data: { role: "member" },
  });
  expect(revoke.status()).toBe(200);
  await expect(page.getByRole("alert").first()).toContainText("NOT_FOUND", { timeout: 12_000 });
  await expect(page.getByRole("link", { name: "查看原任务" })).toHaveCount(0);
  await expect(page.getByText(/PrivateTaskCitation/)).toHaveCount(0);
  await expect(page.getByText(title, { exact: true })).toHaveCount(0, { timeout: 8_000 });
  await expect(page.getByText(/runisle-text-v2/)).toHaveCount(0);
});
