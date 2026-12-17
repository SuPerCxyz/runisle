import { expect, test } from "@playwright/test";
import { execFile } from "node:child_process";
import { createHash, randomUUID } from "node:crypto";
import { mkdir, mkdtemp, readFile, rm, writeFile } from "node:fs/promises";
import { tmpdir } from "node:os";
import { join, resolve } from "node:path";
import { promisify } from "node:util";

const run = promisify(execFile);

test("review a staged Git sync plan, publish it and restore the same bytes", async ({ page, request, baseURL }) => {
  const admin = JSON.parse(await readFile(process.env.RUNISLE_UI_TEST_ADMIN_FILE!, "utf8")).token;
  const outside = JSON.parse(await readFile(process.env.RUNISLE_UI_TEST_OUTSIDER_FILE!, "utf8")).token;
  const headers = { Authorization: "Bearer " + admin };
  const created = await request.post("/api/v1/projects", {
    headers: { ...headers, "Idempotency-Key": randomUUID() }, data: { name: "Git plan " + randomUUID(), project_kind: "mixed" },
  });
  expect(created.status()).toBe(201);
  const project = await created.json();
  const path = "/projects/" + project.project_id;
  const tmp = await mkdtemp(join(tmpdir(), "runisle-console-sync-"));
  try {
    const repository = join(tmp, "source");
    const binary = join(tmp, "connector");
    await run("go", ["build", "-buildvcs=false", "-o", binary, "./cmd/runisle-connector"], { cwd: resolve("..") });
    await mkdir(repository);
    await run("git", ["-C", repository, "init", "-q", "-b", "preview"]);
    const filename = "本地修改.txt";
    const stagedBytes = "index\n";
    const workingBytes = "worktree\n";
    await writeFile(join(repository, filename), stagedBytes);
    const gitEnv = { ...process.env, GIT_CONFIG_NOSYSTEM: "1", GIT_CONFIG_GLOBAL: "/dev/null" };
    await run("git", ["-C", repository, "add", "--", filename], { env: gitEnv });
    await writeFile(join(repository, filename), workingBytes);
    const archive = join(tmp, "archive");
    await run(binary, ["git-archive", "--root", repository, "--output", archive]);
    const env = { ...process.env, RUNISLE_CONNECTOR_API_URL: baseURL!, RUNISLE_CONNECTOR_API_KEY: admin };
    const staged = await run(binary, ["git-stage", "--root", archive, "--project", project.project_id,
      "--connector", "console-test", "--repository", "fixture", "--mount", "src"], { env });
    const manifest = JSON.parse(staged.stdout).manifest_id;

    await page.setViewportSize({ width: 390, height: 844 });
    await page.goto(path);
    await page.getByLabel("API Key").fill(admin);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    await page.getByLabel("Connector 暂存清单 ID").fill(manifest);
    const previewResponse = page.waitForResponse((r) => r.url().endsWith(path + "/repository-sync-plans") && r.request().method() === "POST");
    await page.getByRole("button", { name: "审阅计划" }).click();
    const preview = await previewResponse;
    expect(preview.status()).toBe(200);
    const plan = await preview.json();
    expect(plan.changed_files).toEqual([filename]);
    await page.getByText("新增或修改 (1)", { exact: true }).click();
    await expect(page.getByText(filename, { exact: true })).toBeVisible();
    expect(await (await request.get("/api/v1" + path, { headers })).json()).toMatchObject({
      version: project.version, project_revision_manifest_id: null,
    });
    const planPath = "/api/v1/sync-plans/" + plan.sync_plan_id;
    expect((await request.get(planPath, { headers: { Authorization: "Bearer " + outside } })).status()).toBe(404);
    await page.getByLabel("计划来源").selectOption("plan");
    await page.getByLabel("同步计划 ID").fill(plan.sync_plan_id);
    await page.getByRole("button", { name: "审阅计划" }).click();
    await page.getByRole("button", { name: "应用计划" }).click();
    const publishResponse = page.waitForResponse((r) => r.url().endsWith(planPath + "/apply") && r.request().method() === "POST");
    await page.getByRole("dialog").getByRole("button", { name: "发布 Git 来源版本" }).click();
    const published = await publishResponse;
    expect(published.status()).toBe(201);
    const operation = await published.json();
    expect(operation.state).toBe("succeeded");
    await expect(page.getByRole("link", { name: "查看同步操作" })).toHaveAttribute("href", "/operations/" + operation.operation_id);
    const revision = operation.result_source_import.project_revision_manifest_id;
    await expect(page.getByText(revision, { exact: true })).toBeVisible();
    await page.getByRole("button", { name: "查看来源文件" }).click();
    const files = page.getByRole("list", { name: "来源文件清单" });
    await expect(files).toContainText(filename);
    await expect(files).toContainText(createHash("sha256").update(workingBytes).digest("hex"));
    await page.getByLabel("筛选文件路径").fill("missing.txt");
    await expect(page.getByText("没有匹配此路径的记录。")).toBeVisible();
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
    const record = await (await request.get("/api/v1" + path + "/revisions/" + revision, { headers })).json();
    const restored = join(tmp, "restored");
    await run(binary, ["git-fetch", "--project", project.project_id, "--repository", record.items[0].project_repository_id,
      "--base", revision, "--output", restored], { env });
    expect(await readFile(join(restored, filename), "utf8")).toBe(workingBytes);
    expect((await run("git", ["-C", restored, "show", ":" + filename], { env: gitEnv })).stdout).toBe(stagedBytes);
    await page.getByRole("button", { name: "审阅计划" }).click();
    await expect(page.getByText("项目版本已更新，请用当前版本重新暂存并审阅计划。")).toBeVisible();
    await expect(page.getByRole("button", { name: "应用计划" })).toBeDisabled();

    await page.getByRole("button", { name: "创建工作副本" }).click();
    const dialog = page.getByRole("dialog");
    await dialog.getByLabel("工作副本名称").fill("本地提交");
    await dialog.getByRole("button", { name: "创建工作副本" }).click();
    await expect(page.getByRole("heading", { name: "本地提交" })).toBeVisible();
    const workspacePath = new URL(page.url()).pathname;
    const commit = page.getByRole("button", { name: "提交到工作分支", exact: true });
    await expect(commit).toBeDisabled();
    await page.getByRole("button", { name: "保存检查点" }).click();
    await dialog.getByRole("button", { name: "保存检查点" }).click();
    await expect(commit).toBeEnabled();
    const status = async () => (await request.get("/api/v1" + workspacePath, { headers })).json();
    const first = await status();
    expect(first.git_repositories[0].head_oid).toBe("");
    await commit.click();
    await dialog.getByLabel("提交说明").fill("保存 index");
    const pending = page.waitForResponse((res) => res.url().endsWith(workspacePath + "/commits") && res.request().method() === "POST");
    await dialog.getByRole("button", { name: "提交到工作分支" }).click();
    const accepted = await pending;
    expect(accepted.status()).toBe(202);
    expect(accepted.request().postDataJSON()).toEqual({
      repository_id: record.items[0].project_repository_id, message: "保存 index", expected_head: first.last_checkpoint_id,
    });
    await expect(page.getByRole("link", { name: "查看提交操作" })).toHaveAttribute("href", "/operations/" + (await accepted.json()).operation_id);
    await expect.poll(async () => (await status()).current_generation).toBe(1);
    const previous = await status();
    const oid = previous.git_repositories[0].head_oid;
    expect(oid).toMatch(/^[a-f0-9]{40}$/);
    expect(previous.git_repositories[0].branch_ref).toBe("refs/heads/runisle/" + first.workspace_id);
    await expect(page.getByText(previous.last_checkpoint_id, { exact: true }).first()).toBeVisible();
    await commit.click();
    await dialog.getByLabel("提交内容").selectOption("paths");
    await dialog.getByLabel("提交说明").fill("保存工作树");
    await dialog.getByLabel("工作副本相对路径").fill("../outside");
    await expect(dialog.getByRole("button", { name: "提交到工作分支" })).toBeDisabled();
    await dialog.getByLabel("工作副本相对路径").fill("src/" + filename);
    const selected = page.waitForResponse((res) => res.url().endsWith(workspacePath + "/commits") && res.request().method() === "POST");
    await dialog.getByRole("button", { name: "提交到工作分支" }).click();
    expect((await selected).request().postDataJSON()).toMatchObject({ expected_head: oid, paths: ["src/" + filename] });
    await expect.poll(async () => (await status()).current_generation).toBe(2);
    const current = await status();
    await expect(page.getByText(current.last_checkpoint_id, { exact: true }).first()).toBeVisible();
    await page.getByRole("button", { name: "导出 Git Bundle" }).click();
    const downloading = page.waitForEvent("download");
    await dialog.getByRole("button", { name: "下载 Git Bundle" }).click();
    const bundle = join(tmp, "commits.bundle");
    await (await downloading).saveAs(bundle);
    const verify = join(tmp, "verify");
    await run("git", ["init", "-q", "-b", "check", verify], { env: gitEnv });
    await run("git", ["-C", verify, "bundle", "verify", bundle], { env: gitEnv });
    await run("git", ["-C", verify, "fetch", "--", bundle, current.git_repositories[0].branch_ref], { env: gitEnv });
    expect((await run("git", ["-C", verify, "show", "FETCH_HEAD^:" + filename], { env: gitEnv })).stdout).toBe(stagedBytes);
    expect((await run("git", ["-C", verify, "show", "FETCH_HEAD:" + filename], { env: gitEnv })).stdout).toBe(workingBytes);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  } finally {
    await rm(tmp, { recursive: true, force: true });
  }
});
