import { createHash, randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test, type Page } from "@playwright/test";

async function tokenFromFile(variable: string) {
  const file = process.env[variable];
  if (!file) throw new Error("Use scripts/test-console.sh to create isolated test tenants.");
  const data: { token: string } = JSON.parse(await readFile(file, "utf8"));
  return data.token;
}

async function signIn(page: Page, token: string) {
  await page.getByLabel("API Key").fill(token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
}

test("preview and download a verified browser report", async ({ page, request }, info) => {
  const project = process.env.RUNISLE_UI_TEST_REPORT_PROJECT;
  const run = process.env.RUNISLE_UI_TEST_REPORT_RUN;
  test.skip(!project || !run, "Requires a completed browser test run with an HTML report.");
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const outsider = await tokenFromFile("RUNISLE_UI_TEST_OUTSIDER_FILE");
  const path = `/api/v1/test-runs/${run}/artifacts`;
  const list = await request.get(`${path}?project_id=${project}`, { headers: { Authorization: `Bearer ${token}` } });
  expect(list.ok()).toBe(true);
  const files: { kind: string; artifact_id: string; sha256: string }[] = (await list.json()).items;
  const report = files.find(({ kind }) => kind === "html_report");
  if (!report) throw new Error("The verified run has no HTML report.");
  expect((await request.get(`${path}/${report.artifact_id}`, { headers: { Authorization: `Bearer ${outsider}` } })).status()).toBe(404);

  await page.goto(`/projects/${project}/test-runs/${run}`);
  await signIn(page, token);
  const row = page.getByRole("listitem").filter({ hasText: report.sha256 });
  const title = "预览 HTML 报告";
  const response = page.waitForResponse((receipt) => receipt.url().endsWith(`${path}/${report.artifact_id}`));
  await row.getByRole("button", { name: title }).click();
  expect((await response).status()).toBe(200);
  const preview = page.getByRole("dialog", { name: title });
  const frame = preview.locator(`iframe[title="${title}"]`);
  await expect(frame.contentFrame().getByRole("heading", { name: "Browser test report" })).toBeVisible();
  await expect(frame.contentFrame().getByRole("columnheader", { name: "Framework retries" })).toBeVisible();
  expect(await frame.evaluate((node) => (node as HTMLIFrameElement).contentDocument === null)).toBe(true);
  await expect(frame).toHaveAttribute("sandbox", "");
  await page.setViewportSize({ width: 390, height: 844 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
  await preview.screenshot({ path: info.outputPath("browser-report-mobile.png") });
  await page.keyboard.press("Escape");
  await expect(preview).not.toBeVisible();

  await row.getByRole("button", { name: "下载", exact: true }).click();
  const download = page.waitForEvent("download");
  await page.getByRole("dialog", { name: "下载测试产物" }).getByRole("button", { name: "下载测试产物", exact: true }).click();
  const file = await download;
  expect(file.suggestedFilename()).toBe(`${report.artifact_id}.html`);
  const data = await file.path();
  expect(createHash("sha256").update(await readFile(data)).digest("hex")).toBe(report.sha256);

  const headers = { Authorization: "Bearer " + token };
  const sourcePath = `/api/v1/test-runs/${run}`;
  const getRun = async (id: string) => {
    const response = await request.get(`/api/v1/test-runs/${id}?project_id=${project}`, { headers });
    expect(response.status()).toBe(200);
    return response.json();
  };
  const parent = await getRun(run!);
  const locked = await (await request.get(sourcePath + "/preview", { headers })).json();
  await page.getByRole("button", { name: "预览失败复跑" }).click();
  const derived = page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith(sourcePath + "/retry-previews"));
  await page.getByRole("dialog").getByRole("button", { name: "预览失败复跑" }).click();
  const proposed = await derived;
  expect(proposed.ok()).toBe(true);
  const fixed = await proposed.json();
  expect(fixed.derived_from_run_id).toBe(run);
  expect(fixed.preview.cells).toEqual(locked.preview.cells);
  expect(fixed.preview.preview_id).not.toBe(locked.preview.preview_id);

  await page.getByRole("button", { name: "启动测试运行" }).click();
  const started = page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith("/api/v1/test-runs"));
  await page.getByRole("dialog").getByRole("button", { name: "启动测试运行" }).click();
  const start = await started;
  expect(start.ok()).toBe(true);
  const { test_run_id: childID } = await start.json();
  expect(childID).not.toBe(run);
  await expect(page).toHaveURL(new RegExp(`/test-runs/${childID}$`));
  await expect(page.getByRole("link", { name: run!, exact: true })).toBeVisible();
  await expect.poll(async () => (await getRun(childID)).outcome).toBe("failed");
  const child = await getRun(childID);
  expect(child.project_revision_manifest_id).toBe(parent.project_revision_manifest_id);
  expect(child.jobs[0].attempts[0].attempt_id).not.toBe(parent.jobs[0].attempts[0].attempt_id);
  expect(child.jobs[0].attempts[0].component_workspaces[0].workspace_id)
    .not.toBe(parent.jobs[0].attempts[0].component_workspaces[0].workspace_id);
  expect(child.summary.all_passed).toBe(false);
  expect((await getRun(run!)).version).toBe(parent.version);
  expect((await request.get(`${path}/${report.artifact_id}`, { headers })).status()).toBe(200);
});

test(process.env.RUNISLE_UI_TEST_E2B_SANDBOX
  ? "use and reconnect an E2B Guest terminal with a lost input receipt"
  : "use and reconnect a Native Guest terminal with a lost input receipt", async ({ page, request }, info) => {
  const template = process.env.RUNISLE_UI_TEST_NATIVE_TEMPLATE;
  const existing = process.env.RUNISLE_UI_TEST_E2B_SANDBOX;
  test.skip(!template && !existing, "Requires an isolated Native or E2B Guest.");
  test.setTimeout(90_000);
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const foreign = await tokenFromFile("RUNISLE_UI_TEST_OUTSIDER_FILE");
  const auth = { Authorization: `Bearer ${token}` };
  const nonce = () => ({ ...auth, "Idempotency-Key": randomUUID() });
  const root = "/api/v1";
  let sandboxID = existing;
  if (!sandboxID) {
    const project = await request.post(root + "/projects", { headers: nonce(), data: { name: "Native terminal acceptance" } });
    expect(project.status()).toBe(201);
    const { project_id } = await project.json();
    const create = await request.post(root + "/sandboxes", { headers: nonce(), data: { project_id, template_id: template } });
    expect(create.status()).toBe(202);
    sandboxID = (await create.json()).resource_id;
  }
  const path = `/sandboxes/${sandboxID}`;
  let ptyPath = "";
  try {
    await page.goto(path);
    await signIn(page, token);
    const open = page.getByRole("button", { name: "打开终端", exact: true });
    await expect(open).toBeEnabled({ timeout: 30_000 });
    await open.click();
    await expect(page).toHaveURL(/\?pty=pty_[a-z0-9]+$/);
    const url = new URL(page.url());
    ptyPath = `${root}${path}/ptys/${url.searchParams.get("pty")}`;
    const terminal = page.getByRole("region", { name: "Guest 终端" });
    const input = terminal.getByRole("textbox", { name: "终端输入" });
    const paste = (text: string) => input.evaluate((element, text) => {
      const clipboardData = new DataTransfer();
      clipboardData.setData("text/plain", text);
      element.dispatchEvent(new ClipboardEvent("paste", { clipboardData, bubbles: true, cancelable: true }));
    }, text);
    await expect(terminal.locator(".xterm-rows")).toContainText(/[$#]/);
    expect((await request.get(ptyPath, { headers: { Authorization: `Bearer ${foreign}` } })).status()).toBe(404);

    const read = async () => {
      const response = await request.get(ptyPath, { headers: auth });
      expect(response.status()).toBe(200);
      return response.json() as Promise<{ state: string; cols: number; rows: number; next_input_sequence: number }>;
    };
    const before = await read();
    let lostReceipt = false;
    let inputKey: string | undefined;
    let repetitions = 0;
    const inputRoute = `**${ptyPath}/input`;
    await page.route(inputRoute, async (route) => {
      if (!lostReceipt) {
        inputKey = route.request().headers()["idempotency-key"];
        const receipt = await route.fetch();
        expect(receipt.status()).toBe(200);
        lostReceipt = true;
        await route.abort("failed");
        return;
      }
      expect(route.request().headers()["idempotency-key"]).toBe(inputKey);
      repetitions++;
      await route.continue();
    });
    await input.focus();
    await paste("printf '%s\\n' \"$((11+16))\" >> terminal-evidence.txt; cat terminal-evidence.txt");
    await input.press("Enter");
    const retry = page.getByRole("button", { name: "重试", exact: true });
    await expect(retry).toBeVisible();
    await retry.click();
    await expect(terminal.locator(".xterm-rows")).toContainText("27");
    await expect(retry).toHaveCount(0);
    expect(repetitions).toBe(1);
    await page.unroute(inputRoute);
    const advanced = await read();
    expect(advanced.next_input_sequence).toBeGreaterThan(before.next_input_sequence);

    await page.reload();
    await signIn(page, token);
    await expect(page).toHaveURL(url.href);
    await terminal.scrollIntoViewIfNeeded();
    await expect(terminal.locator(".xterm-rows")).toContainText("27");
    await input.focus();
    await paste("echo reconnect-$((3*7))");
    await input.press("Enter");
    await expect(terminal.locator(".xterm-rows")).toContainText("reconnect-21");
    await page.setViewportSize({ width: 390, height: 844 });
    await expect.poll(async () => (await read()).cols).toBeLessThan(advanced.cols);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
    if (existing) {
      // The real provider receipt above was acknowledged by the API. Also
      // exercise the UI response when the API explicitly refuses a retry.
      await page.route(inputRoute, (route) => route.fulfill({
        status: 409, json: { code: "PTY_INPUT_PENDING", message: "Unconfirmed input", retryable: false },
      }));
      await input.focus();
      await paste("x");
      await expect(page.getByText("无法确认最后一次输入。请先关闭此终端，再检查命令效果。")).toBeVisible();
      await expect(retry).toHaveCount(0);
      await page.unroute(inputRoute);
    } else {
      await terminal.screenshot({ path: info.outputPath("native-terminal-mobile.png") });
    }

    await page.getByRole("button", { name: "关闭终端", exact: true }).click();
    await page.getByRole("dialog", { name: "关闭终端" }).getByRole("button", { name: "关闭终端", exact: true }).click();
    await expect.poll(async () => (await read()).state).toBe("closed");
    await expect(page.getByRole("link", { name: "终端关闭操作" })).toBeVisible();
    const file = await request.get(`${root}${path}/files?path=terminal-evidence.txt`, { headers: auth });
    expect(file.status()).toBe(200);
    expect(Buffer.from((await file.json()).content, "base64").toString()).toBe("27\n");
  } finally {
    if (ptyPath && (await request.get(ptyPath, { headers: auth })).ok()) {
      await request.delete(ptyPath, { headers: nonce() });
      await expect.poll(async () => {
        const response = await request.get(ptyPath, { headers: auth });
        return response.ok() ? (await response.json()).state : response.status();
      }, { timeout: 10_000 }).toBe("closed");
    }
    if (!existing) {
      const terminate = await request.post(root + path + "/kill", { headers: nonce(), data: {} });
      expect(terminate.status()).toBe(202);
      const { operation_id: operationID } = await terminate.json();
      await expect.poll(async () => {
        const response = await request.get(root + "/operations/" + operationID, { headers: auth });
        return (await response.json()).state;
      }, { timeout: 20_000 }).toBe("succeeded");
    }
  }
});

test("manage a project and restore persisted bytes across a tenant boundary", async ({ page, request }, info) => {
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const outsider = await tokenFromFile("RUNISLE_UI_TEST_OUTSIDER_FILE");
  const errors: string[] = [];
  page.on("pageerror", (error) => errors.push(error.message));

  async function api<T>(method: string, path: string, status: number, options?: { data?: unknown; version?: number; auth?: string }) {
    const headers: Record<string, string> = { Authorization: "Bearer " + (options?.auth ?? token) };
    if (method !== "GET" && method !== "PUT") headers["Idempotency-Key"] = randomUUID();
    if (options?.version !== undefined) headers["If-Match"] = JSON.stringify(String(options.version));
    const response = await request.fetch("/api/v1" + path, { method, headers, data: options?.data });
    expect(response.status(), method + " " + path).toBe(status);
    if (status === 204) return undefined as T;
    if (response.headers()["content-type"]?.includes("application/x-tar")) return await response.body() as T;
    return await response.json() as T;
  }

  async function submitDialog(title: string, input?: readonly [string, string]) {
    const dialog = page.getByRole("dialog", { name: title });
    await expect(dialog).toBeVisible();
    if (input) await dialog.getByLabel(input[0]).fill(input[1]);
    await dialog.getByRole("button", { name: title, exact: true }).click();
  }

  await page.goto("/projects");
  await expect(page.getByRole("heading", { name: "登录控制台" })).toBeVisible();
  await signIn(page, "invalid-local-test-key");
  await expect(page.getByRole("alert")).toContainText("AUTH_REQUIRED");
  await signIn(page, token);
  await expect(page.getByRole("heading", { name: "项目", exact: true })).toBeVisible();

  const name = "控制台项目 " + randomUUID().slice(0, 8);
  await page.getByRole("button", { name: "新建项目" }).click();
  await page.getByLabel("项目类型").selectOption("target_only");
  await submitDialog("新建项目", ["项目名称", name]);
  await expect(page.getByRole("heading", { name, exact: true })).toBeVisible();
  const projectPath = new URL(page.url()).pathname;
  const projectID = projectPath.split("/").at(-1);
  const original = await api<{ version: number; project_kind: string; project_revision_manifest_id: string;
    identities: { identity_id: string; verification: { state: string } }[] }>("GET", projectPath, 200);
  expect(original.project_kind).toBe("target_only");

  await page.getByRole("button", { name: "重命名", exact: true }).click();
  await api("PATCH", projectPath, 200, { data: { name: name + " outside" }, version: original.version });
  const changed = name + " 新名称";
  await submitDialog("重命名项目", ["项目名称", changed]);
  const renameDialog = page.getByRole("dialog", { name: "重命名项目" });
  await expect(renameDialog.getByRole("alert")).toContainText("STALE_VERSION");
  await renameDialog.getByRole("button", { name: "刷新版本" }).click();
  await expect(renameDialog.getByLabel("项目名称")).toHaveValue(changed);
  await submitDialog("重命名项目");
  await expect(page.getByRole("heading", { name: changed, exact: true })).toBeVisible();
  await api("GET", projectPath, 404, { auth: outsider });

  await page.getByRole("button", { name: "创建工作副本" }).click();
  await submitDialog("创建工作副本", ["工作副本名称", "文件变更"]);
  await expect(page.getByRole("heading", { name: "文件变更" })).toBeVisible();
  const workspacePath = new URL(page.url()).pathname;

  const payload = Buffer.from("RunIsle persisted browser fixture\n");
  const object = { sha256: createHash("sha256").update(payload).digest("hex"), size: payload.length };
  const { upload_id: upload } = await api<{ upload_id: string }>("POST", "/uploads", 201, { data: { project_id: projectID, chunks: [object] } });
  await api("PUT", "/uploads/" + upload + "/chunks/0", 204, { data: payload });
  const lease = await api<{ lease_id: string; fencing_epoch: number }>("POST", workspacePath + "/lease", 200, { data: { ttl_seconds: 120 } });
  const fence = { lease_id: lease.lease_id, fencing_epoch: lease.fencing_epoch };
  await api("PATCH", workspacePath + "/files", 200, {
    data: {
      ...fence,
      expected_generation: 0,
      changes: [{ path: "fixture.txt", file: { ...object, mode: 0o644, chunks: [object] } }],
    },
  });
  await api("DELETE", workspacePath + "/lease", 200, { data: fence });

  await page.getByRole("button", { name: "刷新", exact: true }).click();
  await expect(page.getByText("有变更", { exact: true })).toBeVisible();
  await expect(page.getByRole("table", { name: "文件清单" })).toContainText("fixture.txt");
  await expect(page.getByRole("table", { name: "新增或修改的文件" })).toContainText(object.sha256);
  await page.getByRole("button", { name: "保存检查点" }).click();
  await submitDialog("保存检查点");
  await expect(page.getByText("已保存到本机", { exact: true })).toBeVisible();
  const saved = await api<{ last_checkpoint_id: string; current_generation: number; checkpoint_generation: number }>("GET", workspacePath, 200);
  expect(saved.checkpoint_generation).toBe(1);
  expect(saved.current_generation).toBe(1);

  await page.getByRole("button", { name: "从检查点恢复" }).click();
  await submitDialog("恢复为新工作副本", ["新工作副本名称", "恢复文件"]);
  await expect(page.getByRole("heading", { name: "恢复文件" })).toBeVisible();
  await expect(page.getByRole("table", { name: "文件清单" })).toContainText(object.sha256);
  const restoredPath = new URL(page.url()).pathname;
  expect(restoredPath).not.toBe(workspacePath);
  const restored = await api<{ last_checkpoint_id: string }>("GET", restoredPath, 200);
  expect(restored.last_checkpoint_id).not.toBe(saved.last_checkpoint_id);
  await api("GET", restoredPath, 404, { auth: outsider });
  for (const format of ["zip", "tar"]) {
    await page.getByRole("button", { name: "导出检查点" }).click();
    const dialog = page.getByRole("dialog", { name: "导出检查点" });
    await expect(dialog).toContainText(restored.last_checkpoint_id);
    await dialog.getByLabel("归档格式").selectOption(format);
    const archiveResponse = page.waitForResponse((response) => {
      const route = new URL(response.url()).pathname;
      const endpoint = `/api/v1${restoredPath}/exports`;
      return format === "tar" ? response.request().method() === "POST" && route === endpoint : route.startsWith(endpoint + "/");
    });
    const [download, response] = await Promise.all([
      page.waitForEvent("download"), archiveResponse,
      dialog.getByRole("button", { name: "导出检查点" }).click(),
    ]);
    expect(response.status()).toBe(200);
    expect(download.suggestedFilename()).toBe(`${restored.last_checkpoint_id}.${format}`);
    const exported = await readFile((await download.path())!);
    const digest = createHash("sha256").update(exported).digest("base64");
    expect(response.headers()["content-digest"]).toBe(`sha-256=:${digest}:`);
    if (format === "tar") expect(exported.includes(payload)).toBe(true);
    else {
      expect(exported.subarray(0, 4).toString("hex")).toBe("504b0304");
      const artifactPath = new URL(response.url()).pathname.slice("/api/v1".length);
      await api("GET", artifactPath, 404, { auth: outsider });
    }
  }
  await page.screenshot({ path: info.outputPath("workspace-desktop.png"), fullPage: true });

  await page.getByRole("link", { name: changed, exact: true }).click();
  const resolveInput = { data: { hints: { manifest_id: original.project_revision_manifest_id } } };
  expect(await api("POST", "/projects/resolve", 200, resolveInput)).toMatchObject({ status: "matched", selected_project_id: projectID });
  const identityPath = projectPath + "/identities/" + original.identities[0].identity_id;
  await api("DELETE", identityPath, 404, { auth: outsider, version: original.version });
  await page.getByRole("button", { name: "撤销身份", exact: true }).click();
  await submitDialog("撤销项目身份");
  await expect(page.getByText("已撤销", { exact: true })).toBeVisible();
  expect(await api("POST", "/projects/resolve", 200, resolveInput)).toMatchObject({ status: "not_found", selected_project_id: null });
  expect((await api<{ last_checkpoint_id: string }>("GET", restoredPath, 200)).last_checkpoint_id).toBe(restored.last_checkpoint_id);

  await page.goto(restoredPath);
  await signIn(page, token);
  await page.getByRole("button", { name: "发布测试套件" }).click();
  await submitDialog("发布测试套件", ["套件名称", "从检查点保存的套件"]);
  await expect(page.getByRole("heading", { name: "操作详情" })).toBeVisible();
  const imported = await api<{ state: string; result_source_import: { project_revision_manifest_id: string; source_id: string;
    test_suite_id: string; test_suite_revision_id: string } }>("GET", new URL(page.url()).pathname, 200);
  expect(imported.state).toBe("succeeded");
  const suite = imported.result_source_import;
  await expect(page.getByText(suite.test_suite_revision_id, { exact: true })).toBeVisible();
  const source = `${projectPath}/revisions/${suite.project_revision_manifest_id}/sources/${suite.source_id}`;
  const suiteManifest = await api<{ files: { path: string; sha256: string }[] }>("GET", source, 200);
  expect(suiteManifest.files).toEqual(expect.arrayContaining([expect.objectContaining({ path: "fixture.txt", sha256: object.sha256 })]));
  await page.getByRole("link", { name: "打开测试计划" }).click();
  await expect(page.getByRole("heading", { name: "测试计划" })).toBeVisible();
  await page.goto(projectPath);
  await signIn(page, token);

  await page.getByRole("button", { name: "绑定身份", exact: true }).click();
  const proofDialog = page.getByRole("dialog", { name: "绑定项目身份" });
  await expect(proofDialog.getByLabel("项目修订 ID")).toHaveValue(suite.project_revision_manifest_id);
  await proofDialog.getByRole("button", { name: "绑定项目身份" }).click();
  await expect(proofDialog).toHaveCount(0);
  await page.getByRole("button", { name: "绑定身份", exact: true }).click();
  await proofDialog.getByLabel("证明类型").selectOption("test_suite");
  await proofDialog.getByLabel("测试套件修订 ID").fill(suite.test_suite_revision_id);
  await proofDialog.getByLabel("测试套件 ID", { exact: true }).fill("unregistered-suite");
  await proofDialog.getByRole("button", { name: "绑定项目身份" }).click();
  await expect(proofDialog.getByText("IDENTITY_UNVERIFIED", { exact: false })).toBeVisible();
  await proofDialog.getByLabel("测试套件 ID", { exact: true }).fill(suite.test_suite_id);
  await proofDialog.getByRole("button", { name: "绑定项目身份" }).click();
  await expect(proofDialog).toHaveCount(0);
  const suiteRow = page.getByRole("listitem").filter({ has: page.getByText("测试套件", { exact: true }) });
  await suiteRow.getByText("查看身份证明", { exact: true }).click();
  const fingerprint = "sha256:" + createHash("sha256").update(suite.test_suite_id).digest("hex");
  await expect(suiteRow.getByText(fingerprint, { exact: true })).toBeVisible();
  await expect(suiteRow.getByText(suite.test_suite_revision_id, { exact: true })).toBeVisible();
  const suiteHints = { data: { hints: { identity_hints: [{ kind: "test_suite", issuer: "runisle",
    credential_free_fingerprint: fingerprint, proof_ref: suite.test_suite_revision_id }] } } };
  expect(await api("POST", "/projects/resolve", 200, suiteHints)).toMatchObject({ status: "matched", selected_project_id: projectID });
  expect(await api("POST", "/projects/resolve", 200, { ...suiteHints, auth: outsider })).toMatchObject({ selected_project_id: null, candidates: [] });

  await page.getByRole("button", { name: "归档", exact: true }).click();
  await submitDialog("归档项目");
  await expect(page.getByRole("heading", { name: "操作详情" })).toBeVisible();
  await expect(page.getByText("成功", { exact: true })).toBeVisible();
  expect((await api<{ state: string }>("GET", projectPath, 200)).state).toBe("archived");
  expect((await api<{ last_checkpoint_id: string }>("GET", workspacePath, 200)).last_checkpoint_id).toBe(saved.last_checkpoint_id);

  await page.getByRole("link", { name: "项目", exact: true }).click();
  await page.getByLabel("项目状态").selectOption("archived");
  await expect(page.getByRole("table", { name: "项目列表" })).toContainText(changed);
  await page.getByRole("link", { name: "运行提供方", exact: true }).click();
  await expect(page.getByText("此租户没有可见的运行提供方。")).toBeVisible();
  await page.getByRole("link", { name: "沙箱", exact: true }).click();
  await expect(page.getByText("此租户没有可见的沙箱。")).toBeVisible();

  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByRole("button", { name: "打开或关闭导航" }).click();
  await page.getByRole("link", { name: "项目", exact: true }).click();
  await expect(page.getByRole("heading", { name: "项目", exact: true })).toBeVisible();
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);
  await page.screenshot({ path: info.outputPath("projects-mobile.png"), fullPage: true });
  await page.getByRole("button", { name: "切换至英文" }).click();
  await expect(page.getByRole("heading", { name: "Projects", exact: true })).toBeVisible();
  await page.getByRole("button", { name: "Toggle theme" }).click();
  await expect(page.locator("html")).toHaveClass("dark");
  expect(errors).toEqual([]);
});

test("open, continue, rebind and close a business session", async ({ page, request }, info) => {
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const outsider = await tokenFromFile("RUNISLE_UI_TEST_OUTSIDER_FILE");
  const headers = { Authorization: "Bearer " + token };
  const fixture = async (name: string) => {
    const response = await request.post("/api/v1/projects", {
      headers: { ...headers, "Idempotency-Key": randomUUID() }, data: { name, project_kind: "empty" },
    });
    expect(response.status()).toBe(201);
    return await response.json() as { project_id: string };
  };
  const first = await fixture("会话源项目 " + randomUUID().slice(0, 8));
  const second = await fixture("Long-lived integration project " + randomUUID());
  await page.goto("/projects/" + first.project_id);
  await signIn(page, token);
  await page.getByRole("link", { name: "查看项目会话" }).click();
  await expect(page.getByLabel("会话项目")).toHaveValue(first.project_id);
  await page.getByRole("button", { name: "开启会话", exact: true }).click();
  await expect(page.getByRole("heading", { name: "会话详情" })).toBeVisible();
  const sessionPath = new URL(page.url()).pathname;
  type SessionView = { version: number; binding_version: number; project_ids: string[]; workspace_ids: string[]; state: string };
  const readSession = async () => {
    const response = await request.get("/api/v1" + sessionPath, { headers });
    expect(response.status()).toBe(200);
    return await response.json() as SessionView;
  };
  const created = await readSession();
  expect(created.project_ids).toEqual([first.project_id]);
  expect(created.workspace_ids).toHaveLength(1);
  const workspace = created.workspace_ids[0];
  await expect(page.getByText("需要选择环境", { exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: workspace })).toBeVisible();

  // PE-014. A binding change must leave the old workspace and its
  // uncheckpointed content accessible without silently saving it.
  const draft = Buffer.from("uncheckpointed session draft");
  const chunk = { sha256: createHash("sha256").update(draft).digest("hex"), size: draft.length };
  const wsPath = "/api/v1/workspaces/" + workspace;
  const post = async (path: string, data: object, status: number) => {
    const response = await request.post(path, { headers: { ...headers, "Idempotency-Key": randomUUID() }, data });
    expect(response.status()).toBe(status);
    return await response.json();
  };
  const upload = await post("/api/v1/uploads", { project_id: first.project_id, chunks: [chunk] }, 201);
  expect((await request.put("/api/v1/uploads/" + upload.upload_id + "/chunks/0", { headers, data: draft })).status()).toBe(204);
  const { lease_id, fencing_epoch } = await post(wsPath + "/lease", { ttl_seconds: 90 }, 200);
  expect((await request.patch(wsPath + "/files", { headers: { ...headers, "Idempotency-Key": randomUUID() },
    data: { lease_id, fencing_epoch, expected_generation: 0, changes: [{ path: "draft.txt", file: { ...chunk, mode: 0o600 } }] } })).status()).toBe(200);
  expect((await request.delete(wsPath + "/lease", { headers: { ...headers, "Idempotency-Key": randomUUID() },
    data: { lease_id, fencing_epoch } })).status()).toBe(200);
  await page.getByLabel("恢复方式").selectOption("continue_workspace");
  await page.getByLabel("工作副本", { exact: true }).selectOption(workspace);
  await page.getByRole("button", { name: "恢复此会话" }).click();
  await expect.poll(async () => (await readSession()).version).toBeGreaterThan(created.version);
  expect((await readSession()).workspace_ids).toEqual([workspace]);

  await page.getByLabel("会话项目").selectOption(second.project_id);
  await page.getByLabel("恢复方式").selectOption("new_from_saved_revision");
  await page.getByRole("button", { name: "恢复此会话" }).click();
  await expect(page.getByRole("alert")).toContainText("BINDING_CONFLICT");
  expect((await readSession()).project_ids).toEqual([first.project_id]);

  await page.getByRole("button", { name: "绑定项目", exact: true }).click();
  const dialog = page.getByRole("dialog", { name: "保存项目绑定" });
  await dialog.getByLabel("会话项目").selectOption(second.project_id);
  await dialog.getByRole("button", { name: "保存项目绑定" }).click();
  await expect(dialog).toBeHidden();
  expect((await readSession()).project_ids).toEqual([second.project_id]);
  await expect(page.getByRole("link", { name: workspace })).toBeVisible();
  const draftRow = page.getByRole("listitem").filter({ has: page.getByRole("link", { name: workspace }) });
  await expect(draftRow).toContainText("有变更");
  await expect(draftRow).toContainText("未保存");
  expect(await (await request.get(wsPath, { headers })).json()).toMatchObject({
    dirty_state: "dirty", current_generation: 1, last_checkpoint_id: null,
  });

  await page.setViewportSize({ width: 390, height: 844 });
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);
  await page.screenshot({ path: info.outputPath("session-mobile.png"), fullPage: true });
  await page.getByRole("button", { name: "解除绑定", exact: true }).click();
  await page.getByRole("dialog", { name: "解除项目绑定" }).getByRole("button", { name: "解除项目绑定" }).click();
  await expect(page.getByText("此会话没有可见项目。")).toBeVisible();
  expect((await readSession()).project_ids).toEqual([]);

  await page.getByRole("button", { name: "关闭会话", exact: true }).click();
  await page.getByRole("dialog", { name: "关闭会话" }).getByRole("button", { name: "关闭会话" }).click();
  await expect(page.getByText("已关闭", { exact: true })).toBeVisible();
  expect((await readSession()).state).toBe("closed");
  expect((await request.get("/api/v1/workspaces/" + workspace, { headers })).status()).toBe(200);
  expect((await request.get("/api/v1" + sessionPath, { headers: { Authorization: "Bearer " + outsider } })).status()).toBe(404);
});

test("create isolated agent runs, cancel and retry from a checkpoint", async ({ page, request }) => {
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const headers = { Authorization: "Bearer " + token };
  const create = async (path: string, status: number, data: object) => {
    const response = await request.post("/api/v1" + path, {
      headers: { ...headers, "Idempotency-Key": randomUUID() }, data,
    });
    expect(response.status()).toBe(status);
    return await response.json();
  };
  const project = await create("/projects", 201, { name: "Agent task " + randomUUID() });
  const session = await create("/sessions/open", 200, {
    explicit_project_id: project.project_id, resume_mode: "new_from_saved_revision",
    baseline: { project_revision_manifest_id: project.project_revision_manifest_id },
  });
  await page.goto("/sessions/" + session.session_id);
  await signIn(page, token);
  await page.getByLabel("任务目标").fill("修改此任务的独立文件副本");
  await page.getByLabel("并行副本数").fill("2");
  await page.getByRole("button", { name: "创建任务" }).click();
  await expect(page.getByRole("heading", { name: "Agent 任务详情" })).toBeVisible();
  const taskPath = new URL(page.url()).pathname;
  const readTask = async () => {
    const response = await request.get("/api/v1" + taskPath, { headers });
    expect(response.status()).toBe(200);
    return await response.json() as { state: string; workspace_ids: string[]; agent_run_ids: string[] };
  };
  const task = await readTask();
  expect(new Set(task.workspace_ids).size).toBe(2);
  expect(task.agent_run_ids).toHaveLength(2);
  for (const workspace of task.workspace_ids) {
    await expect(page.getByRole("link", { name: workspace })).toBeVisible();
  }
  await page.getByRole("button", { name: "取消任务", exact: true }).click();
  await page.getByRole("dialog", { name: "取消任务" }).getByRole("button", { name: "取消任务" }).click();
  await expect.poll(async () => (await readTask()).state).toBe("cancelled");
  await expect(page.getByRole("link", { name: "取消操作记录" })).toBeVisible();
  await page.getByRole("button", { name: "重试执行", exact: true }).first().click();
  await page.getByRole("dialog", { name: "重试执行" }).getByRole("button", { name: "重试执行" }).click();
  await expect.poll(async () => (await readTask()).agent_run_ids.length).toBe(3);
  const retried = await readTask();
  expect(retried.agent_run_ids).toEqual(expect.arrayContaining(task.agent_run_ids));
  expect(retried.workspace_ids.some((id) => !task.workspace_ids.includes(id))).toBe(true);
});

test("search and remove a revision-specific knowledge index", async ({ page, request }) => {
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const headers = { Authorization: "Bearer " + token };
  const write = async (path: string, status: number, data: object, version?: number) => {
    const response = await request.post("/api/v1" + path, {
      headers: { ...headers, "Idempotency-Key": randomUUID(), ...(version === undefined ? {} : { "If-Match": JSON.stringify(String(version)) }) },
      data,
    });
    expect(response.status(), path).toBe(status);
    return await response.json();
  };
  const project = await write("/projects", 201, { name: "知识索引 " + randomUUID() });
  const projectPath = "/projects/" + project.project_id;
  const content = Buffer.from("package example\n\nfunc KnowledgeConsoleMarker() {}\n");
  const chunk = { sha256: createHash("sha256").update(content).digest("hex"), size: content.length };
  const upload = await write("/uploads", 201, { project_id: project.project_id, chunks: [chunk] });
  expect((await request.put("/api/v1/uploads/" + upload.upload_id + "/chunks/0", { headers, data: content })).status()).toBe(204);
  const revision = await write(projectPath + "/sync", 201, {
    source_type: "directory", name: "source", mount_path: ".", base_revision_id: project.project_revision_manifest_id,
    changes: [{ path: "source.go", file: { ...chunk, mode: 0o644, chunks: [chunk] } }],
  }, project.version);
  await page.goto(projectPath);
  await signIn(page, token);
  await page.getByRole("link", { name: "搜索项目知识" }).click();
  await page.getByRole("button", { name: "构建索引", exact: true }).click();
  const build = page.getByRole("dialog", { name: "构建版本索引" });
  await build.getByRole("button", { name: "构建版本索引" }).click();
  await expect(page.getByText("索引已保存", { exact: true })).toBeVisible();
  await page.getByLabel("文件名或关键词").fill("KnowledgeConsoleMarker");
  await page.getByRole("button", { name: "搜索", exact: true }).click();
  await page.getByRole("button", { name: /^source\.go/ }).first().click();
  await expect(page.getByText(revision.project_revision_manifest_id, { exact: true }).first()).toBeVisible();
  await expect(page.getByText(revision.source_revision_id, { exact: true })).toBeVisible();
  await expect(page.getByText("source_code", { exact: true })).toBeVisible();
  await page.getByRole("button", { name: "打开来源清单" }).click();
  await expect(page.getByText("source.go", { exact: true })).toBeVisible();
  const indexes = async () => (await (await request.get("/api/v1" + projectPath + "/knowledge/indexes", { headers })).json()).items;
  const oldIndex = (await indexes())[0];
  await page.getByRole("button", { name: "重建索引", exact: true }).click();
  await page.getByRole("dialog").getByRole("button", { name: "重建原范围" }).click();
  await expect(page.getByText("原范围已重建")).toBeVisible();
  const rebuilt = await indexes();
  expect(rebuilt).toHaveLength(1);
  expect(rebuilt[0]).toMatchObject({ indexer_version: "runisle-text-v2", index_kinds: oldIndex.index_kinds,
    project_revision_manifest_id: revision.project_revision_manifest_id });
  expect(rebuilt[0].index_id).not.toBe(oldIndex.index_id);
  await expect(page.getByText("条目来源")).toHaveCount(0);
  await page.getByRole("button", { name: "删除索引", exact: true }).click();
  await page.getByRole("dialog", { name: "删除版本索引" }).getByRole("button", { name: "删除版本索引" }).click();
  await expect(page.getByText("索引已删除", { exact: true })).toBeVisible();
  await expect(page.getByText("此版本没有匹配条目。")).toBeVisible();
  expect((await request.get("/api/v1" + projectPath + "/revisions/" + revision.project_revision_manifest_id, { headers })).status()).toBe(200);
});

test("change tenant quotas and verify the audit record", async ({ page, request }) => {
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const headers = { Authorization: "Bearer " + token };
  await page.goto("/settings");
  await signIn(page, token);
  await page.getByRole("button", { name: "编辑配额" }).click();
  const dialog = page.getByRole("dialog", { name: "保存资源配额" });
  await dialog.getByLabel("项目上限", { exact: true }).fill("135");
  await dialog.getByLabel("对象存储上限（字节）").fill("104857600");
  await dialog.getByRole("button", { name: "保存资源配额" }).click();
  await expect(page.getByText("配额已更新。")).toBeVisible();

  const identity = await request.get("/api/v1/me", { headers });
  const tenantID = (await identity.json() as { tenant_id: string }).tenant_id;
  const tenant = await request.get("/api/v1/tenants/" + tenantID, { headers });
  expect(tenant.status()).toBe(200);
  const limits = await tenant.json();
  expect(limits.project_limit).toBe(135);
  expect(limits.object_quota_bytes).toBe(104857600);
  const path = "/api/v1/tenants/" + tenantID + "/matrix-quota";
  const previous = await (await request.get(path, { headers })).json();
  await page.getByRole("button", { name: "调整测试矩阵预算" }).click();
  const budget = page.getByRole("dialog", { name: "保存测试矩阵预算" });
  const save = budget.getByRole("button", { name: "保存测试矩阵预算" });
  await expect(save).toBeDisabled();
  await budget.getByLabel("组合上限").fill("6");
  await budget.getByLabel("并行上限").fill("2");
  await budget.getByLabel("每组合平台尝试上限").fill("1");
  await budget.getByLabel("运行总时长上限（秒）").fill("600");
  await save.click();
  await expect(page.getByText("测试矩阵预算已更新。", { exact: true })).toBeVisible();
  const changed = await (await request.get(path, { headers })).json();
  expect(changed).toMatchObject({ max_cells: 6, parallelism_limit: 2, max_platform_attempts: 1, timeout_seconds: 600 });
  await page.setViewportSize({ width: 390, height: 844 });
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);
  await page.getByRole("button", { name: "调整测试矩阵预算" }).click();
  await expect(budget.getByLabel("组合上限")).toHaveAttribute("placeholder", "6");
  await budget.getByLabel("组合上限").fill(String(previous.max_cells));
  await budget.getByLabel("并行上限").fill(String(previous.parallelism_limit));
  await budget.getByLabel("每组合平台尝试上限").fill(String(previous.max_platform_attempts));
  await budget.getByLabel("运行总时长上限（秒）").fill(String(previous.timeout_seconds));
  await save.click();
  await expect(budget).not.toBeVisible();
  await page.setViewportSize({ width: 1300, height: 900 });
  await page.getByRole("link", { name: "审计日志" }).click();
  await expect(page.getByRole("table", { name: "审计记录" })).toContainText("tenant.quota");
  await expect(page.getByRole("table", { name: "审计记录" })).toContainText("tenant.matrix_quota");
  await expect(page.getByRole("table", { name: "审计记录" })).toContainText("timeout_seconds=600");
  await expect(page.getByRole("table", { name: "审计记录" })).toContainText(tenantID);
});

test("filter registered images and recover a saved environment binding", async ({ page, request }, info) => {
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const headers = { Authorization: "Bearer " + token };
  const slug = randomUUID().slice(0, 8);
  const imageNames = [`Container ${slug}`, `Archive ${slug}`];
  for (const [i, imageName] of imageNames.entries()) {
    const response = await request.post("/api/v1/image-catalog", {
      headers: { ...headers, "Idempotency-Key": randomUUID() },
      data: { name: imageName, artifact: { kind: "oci", image_ref: `runisle/fixture-${i}`, image_digest: "sha256:" + String(i + 1).repeat(64) },
        platform: { os: "linux", architecture: "amd64" }, declared_capabilities: [],
        tags: [`ci-${slug}`, i === 0 ? `node-${slug}` : `archive-${slug}`] },
    });
    expect(response.status()).toBe(201);
  }
  const created = await request.post("/api/v1/projects", {
    headers: { ...headers, "Idempotency-Key": randomUUID() }, data: { name: `Environment ${slug}`, project_kind: "empty" },
  });
  expect(created.status()).toBe(201);
  const { project_id: project } = await created.json() as { project_id: string };
  const projectPath = "/projects/" + project;

  await page.goto("/image-catalog");
  await signIn(page, token);
  await expect(page.getByRole("link", { name: imageNames[0] })).toBeVisible();
  await expect(page.getByRole("link", { name: imageNames[1] })).toBeVisible();
  await page.getByText("标签", { exact: true }).click();
  await page.getByLabel(`ci-${slug}`).check();
  await page.getByLabel(`node-${slug}`).check();
  await expect(page.getByText("1 个镜像", { exact: true })).toBeVisible();
  await expect(page.getByRole("link", { name: imageNames[1] })).toHaveCount(0);
  await page.screenshot({ path: info.outputPath("environment-catalog-desktop.png"), fullPage: true });

  const profile = `Workspace profile ${slug}`;
  await page.getByRole("link", { name: "环境配置", exact: true }).click();
  await page.getByRole("button", { name: "新建环境配置" }).click();
  const profileDialog = page.getByRole("dialog", { name: "新建环境配置" });
  await profileDialog.getByLabel("配置名称").fill(profile);
  await profileDialog.getByLabel("内存（MiB）").fill("1024");
  await profileDialog.getByLabel("允许的运行实例 ID（逗号分隔）").fill("fixture-runtime");
  await profileDialog.getByRole("button", { name: "新建环境配置" }).click();
  await expect(page.getByRole("heading", { name: profile })).toBeVisible();
  const profileID = new URL(page.url()).pathname.slice("/environment-profiles/".length);
  expect(profileID).toBeTruthy();
  await page.getByLabel("切换项目").selectOption(project);
  await page.getByRole("navigation", { name: "项目功能" }).getByRole("link", { name: "环境配置" }).click();
  await page.getByRole("button", { name: "绑定配置" }).click();
  const binding = page.getByRole("dialog", { name: "绑定环境配置" });
  await binding.getByRole("combobox", { name: "环境配置修订" }).selectOption(profileID);
  await binding.getByRole("button", { name: "绑定环境配置" }).click();
  await expect(page.getByText(/pinned_revision/)).toBeVisible();

  const saved = await request.get("/api/v1" + projectPath + "/environment-bindings", { headers });
  expect(saved.status()).toBe(200);
  const { items } = await saved.json() as { items: { profile_id: string; task_kind: string; role: string }[] };
  expect(items).toEqual([expect.objectContaining({ profile_id: profileID, task_kind: "develop", role: "workspace" })]);
  await page.reload();
  await signIn(page, token);
  await expect(page.getByRole("link", { name: profile })).toBeVisible();
  await page.screenshot({ path: info.outputPath("project-environments-desktop.png"), fullPage: true });
  await page.getByRole("link", { name: "环境历史", exact: true }).click();
  await expect(page.getByRole("heading", { name: "项目环境历史" })).toBeVisible();
});

test("save a test target and keep a blocked matrix distinct from success", async ({ page, request }, info) => {
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const outsider = await tokenFromFile("RUNISLE_UI_TEST_OUTSIDER_FILE");
  const headers = { Authorization: "Bearer " + token };
  const write = async (path: string, status: number, data: object, version?: number) => {
    const response = await request.post("/api/v1" + path, {
      headers: { ...headers, "Idempotency-Key": randomUUID(), ...(version === undefined ? {} : { "If-Match": JSON.stringify(String(version)) }) }, data,
    });
    expect(response.status(), path).toBe(status);
    return await response.json();
  };
  const project = await write("/projects", 201, { name: "无 Git 测试 " + randomUUID(), project_kind: "empty" });
  const projectPath = "/projects/" + project.project_id;
  const bytes = Buffer.from("module.exports = async () => {};\n");
  const chunk = { sha256: createHash("sha256").update(bytes).digest("hex"), size: bytes.length };
  const upload = await write("/uploads", 201, { project_id: project.project_id, chunks: [chunk] });
  expect((await request.put("/api/v1/uploads/" + upload.upload_id + "/chunks/0", { headers, data: bytes })).status()).toBe(204);
  const revision = await write(projectPath + "/sync", 201, { source_type: "directory", name: "Suite", mount_path: "suite",
    base_revision_id: project.project_revision_manifest_id, changes: [{ path: "fixture.cjs", file: { ...chunk, mode: 0o644, chunks: [chunk] } }],
  }, project.version);

  await page.goto(projectPath + "/test-targets");
  await signIn(page, token);
  await page.getByRole("button", { name: "新建测试目标" }).click();
  const target = page.getByRole("dialog", { name: "新建测试目标" });
  await target.getByLabel("目标名称").fill("Guest loopback");
  await target.getByLabel("允许的来源（每行一个）").fill("http://127.0.0.1:3197");
  await target.getByLabel("网络策略 ID").fill("console-loopback");
  await target.getByLabel("健康检查路径").fill("/health");
  await target.getByRole("button", { name: "新建测试目标" }).click();
  await expect(page.getByRole("heading", { name: "Guest loopback" })).toBeVisible();

  await page.getByRole("navigation", { name: "项目功能" }).getByRole("link", { name: "测试计划" }).click();
  await page.getByRole("button", { name: "新建测试计划" }).click();
  const plan = page.getByRole("dialog", { name: "新建测试计划" });
  await plan.getByLabel("计划名称").fill("固定矩阵");
  await plan.getByRole("combobox", { name: "测试目标", exact: true }).selectOption({ label: "Guest loopback / v1" });
  await plan.getByRole("combobox", { name: "固定测试来源" }).selectOption(revision.source_id);
  await plan.getByLabel("应用入口绝对路径").fill("/workspace/suite/fixture.cjs");
  await plan.getByLabel("套件入口绝对路径").fill("/workspace/suite/fixture.cjs");
  await plan.getByLabel("首次失败后停止派发新组合").check();
  await plan.getByLabel("playwright_firefox 153.0").check();
  await plan.getByLabel("组合上限").fill("1");
  const savePlan = plan.getByRole("button", { name: "新建测试计划" });
  await expect(plan.getByText("预计 2 个必测组合，上限 1。")).toBeVisible();
  await expect(savePlan).toBeDisabled();
  await plan.getByLabel("组合上限").fill("2");
  await savePlan.click();
  await expect(page.getByRole("heading", { name: "固定矩阵" })).toBeVisible();
  const simpleID = new URL(page.url()).pathname.split("/").at(-1);
  const simpleRead = await request.get(`/api/v1/test-plans/${simpleID}?project_id=${project.project_id}`, { headers });
  expect(simpleRead.status()).toBe(200);
  const simple = await simpleRead.json();
  expect(simple.spec.fail_fast).toBe(true);
  await page.getByRole("button", { name: "创建计划修订" }).click();
  const simpleEdit = page.getByRole("dialog", { name: "创建计划修订" });
  await expect(simpleEdit.getByLabel("编辑完整计划 JSON")).not.toBeChecked();
  await expect(simpleEdit.getByLabel("首次失败后停止派发新组合")).toBeChecked();
  await simpleEdit.getByRole("button", { name: "取消", exact: true }).click();
  await page.getByRole("button", { name: "生成固定预览" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "生成固定预览" }).click();
  await expect(page.getByText("固定矩阵预览", { exact: true })).toBeVisible();
  await expect(page.getByText("每组合平台尝试上限", { exact: true })).toBeVisible();
  await expect(page.getByText("平台尝试总数上限", { exact: true })).toBeVisible();
  await expect(page.getByText("运行总时长上限（秒）", { exact: true })).toBeVisible();
  await page.getByText("查看固定组件计划", { exact: true }).first().click();
  await expect(page.getByText("尚未解析出计划", { exact: false }).first()).toBeVisible();
  await page.getByRole("button", { name: "启动测试运行" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "启动测试运行" }).click();
  await expect(page.getByRole("heading", { name: "运行详情" })).toBeVisible();
  await expect(page.getByText("暂无可下载的产物。")).toBeVisible();
  await expect(page.getByText("覆盖未完成", { exact: true })).toBeVisible();
  await expect(page.getByText("全部通过", { exact: true })).toHaveCount(0);

  const runPath = new URL(page.url()).pathname;
  const runID = runPath.split("/").at(-1);
  const readRun = await request.get(`/api/v1/test-runs/${runID}?project_id=${project.project_id}`, { headers });
  expect(readRun.status()).toBe(200);
  expect(await readRun.json()).toMatchObject({ state: "blocked", outcome: "blocked", coverage_complete: false, summary: { required_total: 2, required_passed: 0, all_passed: false } });
  await page.setViewportSize({ width: 390, height: 844 });
  await page.getByRole("button", { name: "切换主题" }).click();
  await expect(page.locator("html")).toHaveClass("dark");
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);
  await page.screenshot({ path: info.outputPath("test-run-mobile-dark.png"), fullPage: true });

  await page.goto("/test-plans");
  await signIn(page, token);
  await page.getByLabel("项目名称", { exact: true }).fill(project.name);
  await page.getByRole("button", { name: "查找项目" }).click();
  await page.getByRole("main").getByRole("link", { name: project.name, exact: true }).click();
  await page.getByRole("button", { name: "新建测试计划" }).click();
  const topology = page.getByRole("dialog", { name: "新建测试计划" });
  await topology.getByLabel("计划名称").fill("独立组合计划");
  await topology.getByRole("combobox", { name: "测试目标", exact: true }).selectOption({ label: "Guest loopback / v1" });
  await topology.getByRole("combobox", { name: "固定测试来源" }).selectOption(revision.source_id);
  await expect(topology.getByText(/应用和浏览器在同一虚拟机内运行/)).toBeVisible();
  await expect(topology.getByLabel("运行拓扑")).toHaveCount(0);
  await expect(topology.getByRole("button", { name: "添加依赖服务" })).toHaveCount(0);
  await topology.getByLabel("应用入口绝对路径").fill("/workspace/suite/fixture.cjs");
  await topology.getByLabel("套件入口绝对路径").fill("/workspace/suite/fixture.cjs");
  await topology.getByLabel("每个组合最多尝试次数").selectOption("2");
  await expect(topology.getByLabel("断言失败")).toBeChecked();
  await topology.getByLabel("执行超时").check();
  await topology.getByRole("button", { name: "新建测试计划" }).click();
  await expect(page.getByRole("heading", { name: "独立组合计划" })).toBeVisible();
  const planID = new URL(page.url()).pathname.split("/").at(-1);
  const stored = await request.get(`/api/v1/test-plans/${planID}?project_id=${project.project_id}`, { headers });
  expect(stored.status()).toBe(200);
  const savedSpec = (await stored.json()).spec;
  expect(savedSpec.retry_policy).toMatchObject({ max_platform_attempts: 2, max_framework_retries: 0,
    preserve_failed_attempts: true, retry_on: ["assertion_failed", "timed_out"] });
  expect(savedSpec.environments).toEqual([
    expect.objectContaining({ role: "test_runner", component_key: "runner", depends_on: [], expose_ports: [3197] }),
  ]);
  expect(savedSpec.environments[0].service_bindings).toBeUndefined();
  await page.getByRole("button", { name: "生成固定预览" }).click();
  await page.getByRole("dialog").getByRole("button", { name: "生成固定预览" }).click();
  await expect(page.getByText("固定矩阵预览", { exact: true })).toBeVisible();
  await expect(page.getByText("必测受阻", { exact: true })).toBeVisible();
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);

  const externalSpec = structuredClone(simple.spec);
  externalSpec.matrix.generation = "include_only";
  externalSpec.matrix.include = [{ selections: [{ axis_id: "browser", value_id: "firefox" }], reason: "Pinned browser selection" }];
  externalSpec.browser_execution.context = { locale: "zh-CN", viewport: { width: 1024, height: 768 } };
  const advanced = await write("/test-plans", 201, { project_id: project.project_id, name: "筛选组合", spec: externalSpec });
  await page.goto(`${projectPath}/test-plans/${advanced.test_plan_id}`);
  await signIn(page, token);
  await page.getByRole("button", { name: "创建计划修订" }).click();
  const exact = page.getByRole("dialog", { name: "创建计划修订" });
  await expect(exact.getByLabel("编辑完整计划 JSON")).toBeChecked();
  await expect(exact.getByLabel("编辑完整计划 JSON")).toBeDisabled();
  expect(JSON.parse(await exact.getByLabel("完整计划规范（JSON）").inputValue())).toEqual(advanced.spec);
  await exact.getByLabel("计划名称").fill("重命名后保留组合");
  await exact.getByRole("button", { name: "创建计划修订" }).click();
  await expect(page.getByRole("heading", { name: "重命名后保留组合" })).toBeVisible();
  const revised = await request.get(`/api/v1/test-plans/${advanced.test_plan_id}?project_id=${project.project_id}`, { headers });
  expect(revised.status()).toBe(200);
  expect(await revised.json()).toMatchObject({ revision_number: 2, spec_sha256: advanced.spec_sha256, spec: advanced.spec });

  await page.goto("/knowledge?project=" + project.project_id);
  await signIn(page, token);
  await page.getByRole("button", { name: "构建索引", exact: true }).click();
  await page.getByRole("dialog").getByLabel("个人任务与测试记录").check();
  await page.getByRole("dialog").getByRole("button", { name: "构建版本索引" }).click();
  await expect(page.getByText("索引已保存", { exact: true })).toBeVisible();
  await page.getByLabel("文件名或关键词").fill(runID!);
  await page.getByRole("button", { name: "搜索", exact: true }).click();
  await page.getByRole("button", { name: /^test_result\// }).click();
  await expect(page.getByText(/outcome=blocked required_passed=0 required_total=2/).first()).toBeVisible();
  await page.getByRole("link", { name: "查看测试结果" }).click();
  await expect(page.getByRole("heading", { name: "运行详情" })).toBeVisible();
  await expect(page.getByText("覆盖未完成", { exact: true })).toBeVisible();

  await page.goto("/test-runs/" + runID + "?project_id=" + project.project_id);
  await signIn(page, outsider);
  await expect(page.getByRole("alert")).toContainText("该资源不可访问。");
});

test("inspect a Git project and enforce the remote probe allowlist", async ({ page, request }) => {
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const headers = { Authorization: "Bearer " + token };
  const created = await request.post("/api/v1/projects", {
    headers: { ...headers, "Idempotency-Key": randomUUID() }, data: { name: `Git ${randomUUID()}`, project_kind: "git" },
  });
  expect(created.status()).toBe(201);
  const project = await created.json();
  const projectPath = `/projects/${project.project_id}`;
  await page.goto(projectPath);
  await signIn(page, token);
  await page.getByLabel("仓库 HTTPS 地址").fill("https://repo.example.invalid/demo.git");
  await page.getByRole("button", { name: "查询仓库" }).click();
  await expect(page.getByText("尚未探测", { exact: true })).toBeVisible();
  await expect(page.getByText("没有可读的匹配仓库", { exact: true })).toBeVisible();

  await page.getByLabel("连接允许的远端").check();
  await page.getByLabel("检查引用（可选）").fill("refs/heads/main");
  await page.getByRole("button", { name: "查询仓库" }).click();
  await expect(page.getByRole("alert")).toContainText("FORBIDDEN");
  await expect(page.getByText("尚未探测", { exact: true })).toHaveCount(0);
  const latest = await request.get("/api/v1" + projectPath, { headers });
  expect(latest.status()).toBe(200);
  expect(await latest.json()).toMatchObject({ version: project.version, project_revision_manifest_id: null });
});

test("open browser providers with an unconfigured tenant", async ({ page, request }) => {
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  await page.goto("/runtime-providers");
  await signIn(page, token);
  await page.getByRole("link", { name: "浏览器提供方" }).click();
  await expect(page.getByRole("heading", { name: "浏览器提供方" })).toBeVisible();
  await expect(page.getByText("当前租户未登记远程浏览器。")).toBeVisible();
  const providers = await request.get("/api/v1/browser-providers", { headers: { Authorization: "Bearer " + token } });
  expect(providers.status()).toBe(200);
  expect(await providers.json()).toEqual({ items: [] });
});

test("inspect the authorized MCP endpoint and its tool contract", async ({ page }) => {
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  await page.goto("/runtime-providers");
  await signIn(page, token);
  await page.getByRole("link", { name: "MCP", exact: true }).click();
  await expect(page.getByRole("heading", { name: "MCP", exact: true })).toBeVisible();
  await expect(page.getByText("2026-07-28 · 2025-11-25", { exact: true })).toBeVisible();
  await expect(page.getByText(new URL("/mcp", page.url()).href, { exact: true })).toBeVisible();
  await page.getByLabel("搜索工具").fill("project_get");
  await page.getByRole("button", { name: "project_get", exact: true }).click();
  await expect(page.getByLabel("输入 Schema", { exact: true })).toContainText("project_id");
  await expect(page.getByLabel("输出 Schema", { exact: true })).toContainText("request_id");
  await page.setViewportSize({ width: 390, height: 844 });
  await expect.poll(() => page.evaluate(() => document.documentElement.scrollWidth)).toBe(390);
});

test("show the hard deadline cleanup and its last confirmed checkpoint", async ({ page, request }) => {
  test.skip(process.env.RUNISLE_UI_TEST_E2B !== "1", "Requires an isolated E2B test endpoint and a fixed RunIsle image.");
  test.setTimeout(45_000);
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const headers = { Authorization: "Bearer " + token };
  const projectResponse = await request.post("/api/v1/projects", {
    headers: { ...headers, "Idempotency-Key": randomUUID() }, data: { name: "Hard deadline " + randomUUID() },
  });
  expect(projectResponse.status()).toBe(201);
  const project = await projectResponse.json();
  const workspaceResponse = await request.post("/api/v1/workspaces", {
    headers: { ...headers, "Idempotency-Key": randomUUID() },
    data: { project_id: project.project_id, base_revision: project.project_revision_manifest_id, name: "Before expiry" },
  });
  expect(workspaceResponse.status()).toBe(201);
  const workspace = (await workspaceResponse.json()).workspace_id;
  const template = process.env.RUNISLE_E2B_TEMPLATE_REVISION;
  expect(template).toBeTruthy();
  const sandboxResponse = await request.post("/api/v1/sandboxes", {
    headers: { ...headers, "Idempotency-Key": randomUUID() },
    data: { project_id: project.project_id, workspace_ids: [workspace], template_id: template,
      lifecycle_policy: { hard_expires_at: new Date(Date.now() + 12_000).toISOString() } },
  });
  expect(sandboxResponse.status()).toBe(202);
  const { resource_id: sandbox } = await sandboxResponse.json();
  await page.goto(`/sandboxes/${sandbox}`);
  await signIn(page, token);
  await expect(page.getByText("硬期限回收", { exact: true })).toBeVisible({ timeout: 25_000 });
  const response = await request.get(`/api/v1/sandboxes/${sandbox}/readiness`, { headers });
  expect(response.status()).toBe(200);
  const expiry = (await response.json()).hard_expiry;
  expect(expiry.operation_id).toBeTruthy();
  expect(["KILLING", "KILLED", "UNKNOWN"]).toContain(expiry.state);
  const checkpoint = await request.get(`/api/v1/workspaces/${workspace}`, { headers });
  expect(checkpoint.status()).toBe(200);
  expect(expiry.last_checkpoint_id).toBe((await checkpoint.json()).last_checkpoint_id);
  await expect(page.getByText(expiry.last_checkpoint_id, { exact: true })).toBeVisible();
  await page.getByRole("link", { name: expiry.operation_id, exact: true }).click();
  await expect(page.getByRole("heading", { name: "操作详情" })).toBeVisible();
  const outsider = await tokenFromFile("RUNISLE_UI_TEST_OUTSIDER_FILE");
  const denied = await request.get(`/api/v1/sandboxes/${sandbox}/readiness`, { headers: { Authorization: "Bearer " + outsider } });
  expect(denied.status()).toBe(404);
});

test("control an E2B Guest from the sandbox console", async ({ page, request }) => {
  test.skip(process.env.RUNISLE_UI_TEST_E2B !== "1", "Requires a dedicated E2B Embed and a fixed RunIsle test image.");
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const headers = { Authorization: "Bearer " + token };
  const created = await request.post("/api/v1/projects", {
    headers: { ...headers, "Idempotency-Key": randomUUID() }, data: { name: "Runtime UI " + randomUUID() },
  });
  expect(created.status()).toBe(201);
  const project = await created.json();
  const template = process.env.RUNISLE_E2B_TEMPLATE_REVISION;
  expect(template).toBeTruthy();
  await page.goto("/sandboxes");
  await signIn(page, token);
  await page.getByRole("button", { name: "新建沙箱" }).click();
  const dialog = page.getByRole("dialog", { name: "新建沙箱" });
  await dialog.getByLabel("沙箱名称").fill("控制台实测");
  await dialog.getByLabel("项目", { exact: true }).selectOption(project.project_id);
  await dialog.getByLabel("模板修订").selectOption(template!);
  await dialog.getByRole("button", { name: "新建沙箱" }).click();
  await expect(page.getByRole("heading", { name: "沙箱详情" })).toBeVisible();
  const sandboxPath = "/api/v1" + new URL(page.url()).pathname;
  const state = async () => {
    const response = await request.get(sandboxPath, { headers });
    expect(response.status()).toBe(200);
    return (await response.json() as { state: string; guest_agent_ready: boolean }).state;
  };
  try {
    await expect.poll(state).toBe("RUNNING");
    await page.getByRole("button", { name: "执行命令" }).click();
    await page.getByLabel("可执行文件绝对路径").fill("/usr/bin/cp");
    await page.getByLabel("参数（JSON 数组）").fill(JSON.stringify(["/opt/runisle/share/build", "/workspace/console-marker"]));
    await page.getByRole("button", { name: "在 Guest 执行" }).click();
    await expect(page.getByText("已退出", { exact: true })).toBeVisible();
    await page.getByRole("button", { name: "读取文件" }).click();
    await page.getByLabel("相对于工作副本的文件路径").fill("console-marker");
    await page.getByRole("button", { name: "读取", exact: true }).click();
    await expect(page.getByText(process.env.RUNISLE_E2B_BUILD_MARKER_SHA256!, { exact: true })).toBeVisible();

    await page.getByRole("button", { name: "休眠", exact: true }).click();
    await page.getByRole("dialog", { name: "休眠" }).getByRole("button", { name: "休眠", exact: true }).click();
    await expect.poll(state).toBe("HIBERNATED");
    await page.getByRole("button", { name: "从休眠恢复" }).click();
    await page.getByRole("dialog", { name: "从休眠恢复" }).getByRole("button", { name: "从休眠恢复" }).click();
    await expect.poll(state).toBe("RUNNING");
    await page.getByRole("button", { name: "终止沙箱" }).click();
    await page.getByRole("dialog", { name: "终止沙箱" }).getByRole("button", { name: "终止沙箱" }).click();
    await expect.poll(state).toBe("KILLING");
    await page.getByRole("button", { name: "核验运行状态" }).click();
    await page.getByRole("dialog", { name: "核验运行状态" }).getByRole("button", { name: "核验运行状态" }).click();
    await expect.poll(state).toBe("KILLED");
    const readiness = await request.get(sandboxPath + "/readiness", { headers });
    expect((await readiness.json()).provider_termination_accepted_at).toBeTruthy();

    const response = await request.get(sandboxPath + "/events", { headers });
    expect(response.status()).toBe(200);
    const events: { items: { type: string; message: string; operation_id?: string }[] } = await response.json();
    const operationID = events.items.find((event) => event.type === "sandbox.observed" && event.message === "KILLED")?.operation_id;
    if (!operationID) throw new Error("The sandbox termination did not record an operation event.");
    const operations = page.getByRole("table", { name: "沙箱事件" });
    const link = operations.getByRole("link", { name: "sandbox.observed", exact: true }).and(
      operations.locator(`a[href="/operations/${operationID}"]`),
    );
    await expect(link).toBeVisible();
    await link.click();
    await expect(page).toHaveURL(new URL(`/operations/${operationID}`, page.url()).href);
    const outsider = await tokenFromFile("RUNISLE_UI_TEST_OUTSIDER_FILE");
    const denied = await request.get(sandboxPath + "/events", { headers: { Authorization: "Bearer " + outsider } });
    expect(denied.status()).toBe(404);
  } finally {
    const current = await state();
    if (["RUNNING", "HIBERNATED", "UNKNOWN"].includes(current)) {
      await request.post(sandboxPath + "/kill", { headers: { ...headers, "Idempotency-Key": randomUUID() }, data: {} });
    }
  }
});

test("open a business session and observe its E2B Guest readiness", async ({ page, request }) => {
  test.skip(process.env.RUNISLE_UI_TEST_E2B !== "1", "Requires a dedicated E2B Embed and a fixed RunIsle test image.");
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const headers = { Authorization: "Bearer " + token };
  const template = process.env.RUNISLE_E2B_TEMPLATE_REVISION;
  expect(template).toBeTruthy();
  const pendingCleanup = new Set<string>();
  const write = async (path: string, data: object, status: number, version?: number) => {
    const response = await request.post("/api/v1" + path, {
      headers: { ...headers, "Idempotency-Key": randomUUID(), ...(version === undefined ? {} : { "If-Match": JSON.stringify(String(version)) }) },
      data,
    });
    expect(response.status(), path).toBe(status);
    return await response.json();
  };
  const read = async (path: string) => {
    const response = await request.get("/api/v1" + path, { headers });
    expect(response.status(), path).toBe(200);
    return await response.json();
  };
  const waitForOperation = async (id: string) => {
    await expect.poll(async () => {
      const operation = await read("/operations/" + id);
      return operation.state === "failed" ? operation.error_code : operation.state;
    }, { timeout: 15_000 }).toBe("succeeded");
  };
  const removeGuest = async (id: string) => {
    const result = await write(`/sandboxes/${id}/kill`, {}, 202);
    await waitForOperation(result.operation_id);
    const reconciliation = await write(`/sandboxes/${id}/reconcile`, {}, 202);
    await waitForOperation(reconciliation.operation_id);
    expect((await read(`/sandboxes/${id}`)).state).toBe("KILLED");
    expect((await read(`/sandboxes/${id}/readiness`)).provider_termination_accepted_at).toBeTruthy();
    pendingCleanup.delete(id);
  };

  const project = await write("/projects", { name: "Live session " + randomUUID(), project_kind: "empty" }, 201);
  const bytes = Buffer.from("Fixed E2B session source\n");
  const chunk = { sha256: createHash("sha256").update(bytes).digest("hex"), size: bytes.length };
  const upload = await write("/uploads", { project_id: project.project_id, chunks: [chunk] }, 201);
  expect((await request.put("/api/v1/uploads/" + upload.upload_id + "/chunks/0", { headers, data: bytes })).status()).toBe(204);
  await write(`/projects/${project.project_id}/sync`, {
    source_type: "directory", name: "Saved input", mount_path: ".", base_revision_id: project.project_revision_manifest_id,
    changes: [{ path: "fixture.txt", file: { ...chunk, mode: 0o644, chunks: [chunk] } }],
  }, 201, project.version);
  try {
    const seed = await write("/sandboxes", { project_id: project.project_id, template_id: template }, 202);
    pendingCleanup.add(seed.resource_id);
    await waitForOperation(seed.operation_id);
    const probe = await write(`/sandboxes/${seed.resource_id}/image-probe`, {}, 202);
    await waitForOperation(probe.operation_id);
    await removeGuest(seed.resource_id);

    await page.goto("/sessions");
    await signIn(page, token);
    await page.getByLabel("会话项目").selectOption(project.project_id);
    await page.getByRole("button", { name: "开启会话", exact: true }).click();
    await expect(page.getByRole("heading", { name: "会话详情" })).toBeVisible();
    const sessionPath = new URL(page.url()).pathname;
    const session = await read(sessionPath);
    expect(session.sandbox_id).toBeTruthy();
    pendingCleanup.add(session.sandbox_id);
    const guestPath = "/sandboxes/" + session.sandbox_id;
    await expect(page.getByText("已就绪", { exact: true })).toHaveCount(5, { timeout: 15_000 });
    const stored = await read(guestPath + "/files?path=fixture.txt");
    expect(stored.sha256).toBe(chunk.sha256);
    expect(Buffer.from(stored.content, "base64")).toEqual(bytes);

    const changed = Buffer.from("Updated inside the running Guest\n");
    const changedDigest = createHash("sha256").update(changed).digest("hex");
    await page.getByRole("link", { name: "查看沙箱" }).click();
    await page.getByRole("button", { name: "读取文件" }).click();
    await page.getByLabel("相对于工作副本的文件路径").fill("fixture.txt");
    await page.getByRole("button", { name: "读取", exact: true }).click();
    await expect(page.getByText(chunk.sha256, { exact: true })).toBeVisible();
    await page.getByRole("button", { name: "编辑文件" }).click();
    const edit = page.getByRole("dialog", { name: "保存 Guest 文件" });
    await edit.getByLabel("文件内容").fill(changed.toString("utf8"));
    await edit.getByRole("button", { name: "保存 Guest 文件" }).click();
    await expect(page.getByText(changedDigest, { exact: true })).toBeVisible();
    await expect(page.getByText("已写入 Guest 文件", { exact: true })).toBeVisible();
    await page.goBack();
    const workspacePath = "/workspaces/" + session.workspace_ids[0];
    const beforeSave = await read(workspacePath);
    await page.getByRole("link", { name: session.workspace_ids[0], exact: true }).click();
    await page.getByRole("button", { name: "保存检查点", exact: true }).click();
    const save = page.getByRole("dialog", { name: "保存检查点" });
    await expect(save.getByLabel("包含 Guest 中的新文件")).toBeChecked();
    await save.getByRole("button", { name: "保存检查点", exact: true }).click();
    await expect(page.getByRole("link", { name: "检查点保存操作" })).toBeVisible();
    await expect(page.getByText("检查点已保存", { exact: false })).toBeVisible({ timeout: 15_000 });
    const checkpoint = await read(workspacePath);
    expect(checkpoint.last_checkpoint_id).not.toBe(beforeSave.last_checkpoint_id);
    expect(checkpoint.checkpoint_generation).toBe(beforeSave.current_generation + 1);
    const manifest = await read(workspacePath + "/files");
    expect(manifest.files).toEqual(expect.arrayContaining([expect.objectContaining({ path: "fixture.txt", sha256: changedDigest })]));

    await page.goto(sessionPath);
    await signIn(page, token);
    await expect(page.getByRole("link", { name: "查看沙箱" })).toHaveAttribute("href", guestPath);
    await expect(page.getByText("已就绪", { exact: true })).toHaveCount(5);
  } finally {
    for (const id of pendingCleanup) {
      const instance = await read("/sandboxes/" + id);
      if (instance.provider_sandbox_id) await removeGuest(id);
    }
  }
});

test("set, clear and observe scheduled Sandbox deletion", async ({ page, request }) => {
  const template = process.env.RUNISLE_UI_TEST_SCHEDULE_TEMPLATE;
  test.skip(!template, "Requires a configured Sandbox lifecycle endpoint.");
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const headers = { Authorization: "Bearer " + token };
  const nonce = () => ({ ...headers, "Idempotency-Key": randomUUID() });
  const project = await request.post("/api/v1/projects", { headers: nonce(), data: { name: "Sandbox deletion" } });
  expect(project.status()).toBe(201);
  const { project_id } = await project.json();
  const create = await request.post("/api/v1/sandboxes", { headers: nonce(), data: { project_id, template_id: template } });
  expect(create.status()).toBe(202);
  const { resource_id } = await create.json();
  const path = "/sandboxes/" + resource_id;
  const box = async () => {
    const response = await request.get("/api/v1" + path, { headers });
    expect(response.status()).toBe(200);
    return await response.json() as { state: string; hard_expires_at: string };
  };
  const readiness = async () => {
    const response = await request.get("/api/v1" + path + "/readiness", { headers });
    expect(response.status()).toBe(200);
    return await response.json();
  };
  await expect.poll(async () => (await box()).state).toBe("RUNNING");
  const originalHard = (await box()).hard_expires_at;
  await page.goto("/lifecycle");
  await signIn(page, token);
  async function openPolicy() {
    const row = page.getByRole("row").filter({ has: page.getByRole("link", { name: resource_id, exact: true }) });
    await row.getByRole("button", { name: "查看策略" }).click();
    await expect(page.getByText("策略与回收记录", { exact: true })).toBeVisible();
  }
  await openPolicy();
  await page.getByRole("link", { name: "管理此沙箱" }).click();
  await expect(page).toHaveURL(new RegExp(path + "$"));
  const edit = page.getByRole("button", { name: "设置期限与提醒" });
  const localDateTime = (seconds: number) => {
    const now = new Date(Date.now() + seconds * 1000);
    return new Date(now.valueOf() - now.getTimezoneOffset() * 60_000).toISOString().slice(0, 19);
  };
  async function schedule(seconds: number, warning: number) {
    await edit.click();
    const dialog = page.getByRole("dialog", { name: "保存期限与提醒" });
    const value = localDateTime(seconds);
    await dialog.getByLabel("删除时间（本地时间）").fill(value);
    await dialog.getByLabel("提前提醒秒数（0 为关闭）").fill(String(warning));
    const response = page.waitForResponse((res) => res.url().endsWith(path + "/lifecycle-policy") && res.request().method() === "PATCH");
    await dialog.getByRole("button", { name: "保存期限与提醒" }).click();
    expect((await response).status()).toBe(200);
    await expect(dialog).not.toBeVisible();
    expect(Date.parse((await readiness()).delete_at)).toBe(Date.parse(value));
  }

  try {
    await schedule(120, 15);
    const scheduledAt = (await readiness()).delete_at;
    await page.getByRole("link", { name: "生命周期", exact: true }).click();
    await openPolicy();
    await expect(page.getByText("定时删除", { exact: true }).locator("..").locator("time")).toHaveAttribute("datetime", scheduledAt);
    await page.getByRole("link", { name: "管理此沙箱" }).click();
    await page.getByRole("button", { name: "取消定时删除" }).click();
    const cancel = page.getByRole("dialog", { name: "取消定时删除" });
    await cancel.getByRole("button", { name: "取消定时删除" }).click();
    await expect(cancel).not.toBeVisible();
    expect((await readiness()).delete_at).toBeNull();
    await schedule(10, 15);
    await expect(page.getByText("sandbox.expiration_warning", { exact: true })).toBeVisible({ timeout: 7500 });
    expect((await box()).hard_expires_at).toBe(originalHard);
    await expect.poll(async () => (await box()).state, { timeout: 15_000 }).toBe("DELETED");
    const evidence = page.getByText("定时删除回收", { exact: true });
    await expect(evidence).toBeVisible({ timeout: 7500 });
    const receipt = await readiness();
    expect(receipt.hard_expiry.reason).toBe("delete_at");
    expect(receipt.hard_expiry.state).toBe("DELETED");
    await page.getByRole("link", { name: "生命周期", exact: true }).click();
    await openPolicy();
    const operation = page.getByRole("link", { name: receipt.hard_expiry.operation_id });
    await expect(operation).toHaveAttribute("href", "/operations/" + receipt.hard_expiry.operation_id);
    await page.setViewportSize({ width: 390, height: 844 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
    const fetched = page.waitForResponse((res) => res.url().endsWith("/api/v1/operations/" + receipt.hard_expiry.operation_id));
    await operation.click();
    expect((await fetched).status()).toBe(200);
    await expect(page.getByRole("heading", { name: "操作详情" })).toBeVisible();
  } finally {
    if ((await box()).state === "RUNNING") {
      await request.post("/api/v1" + path + "/kill", { headers: nonce(), data: {} });
    }
  }
});

test("apply idle pause and resume the same Native Guest without resetting its running budget", async ({ page, request }) => {
  const template = process.env.RUNISLE_UI_TEST_NATIVE_BUDGET_TEMPLATE;
  test.skip(!template, "Requires a Native Host with resident pause and graceful shutdown.");
  test.setTimeout(90_000);
  const token = await tokenFromFile("RUNISLE_UI_TEST_ADMIN_FILE");
  const headers = { Authorization: "Bearer " + token };
  const nonce = () => ({ ...headers, "Idempotency-Key": randomUUID() });
  const project = await request.post("/api/v1/projects", { headers: nonce(), data: { name: "Native runtime budget " + randomUUID() } });
  expect(project.status()).toBe(201);
  const { project_id } = await project.json();
  const op = await request.post("/api/v1/sandboxes", {
    headers: nonce(),
    data: { project_id, template_id: template, lifecycle_policy: { max_runtime_seconds: 90 } },
  });
  expect(op.status()).toBe(202);
  const { resource_id } = await op.json();
  const path = "/sandboxes/" + resource_id;
  async function read(suffix = "") {
    const response = await request.get("/api/v1" + path + suffix, { headers });
    expect(response.status(), response.ok() ? undefined : await response.text()).toBe(200);
    return response.json();
  }
  async function setIdle(duration: string, action: string) {
    await page.getByRole("button", { name: "编辑运行与空闲策略" }).click();
    const dialog = page.getByRole("dialog", { name: "保存运行与空闲策略" });
    await dialog.getByLabel("空闲超时秒数").fill(duration);
    await dialog.getByLabel("空闲动作").selectOption(action);
    await dialog.getByRole("button", { name: "保存运行与空闲策略" }).click();
    await expect(dialog).not.toBeVisible();
  }
  try {
    await expect.poll(async () => (await read()).state, { timeout: 20_000 }).toBe("RUNNING");
    const original = await read();
    const start = (await read("/readiness")).runtime_budget;
    expect(start.max_runtime_seconds).toBe(90);
    await page.goto(path);
    await signIn(page, token);
    const seeded = await request.put("/api/v1" + path + "/files", {
      headers: nonce(), data: { path: "budget.txt", encoding: "utf8", content: "initial\n", expected_sha256: null },
    });
    expect(seeded.status(), seeded.ok() ? undefined : await seeded.text()).toBe(200);
    await page.getByRole("button", { name: "刷新", exact: true }).click();
    await page.getByRole("button", { name: "读取文件" }).click();
    await page.getByLabel("相对于工作副本的文件路径").fill("budget.txt");
    await page.getByRole("button", { name: "读取", exact: true }).click();
    await page.getByRole("button", { name: "编辑文件" }).click();
    const file = page.getByRole("dialog", { name: "保存 Guest 文件" });
    await file.getByLabel("文件内容").fill("persisted through resident pause\n");
    await file.getByRole("button", { name: "保存 Guest 文件" }).click();
    await expect(file).not.toBeVisible();
    const written = (await read("/readiness")).runtime_budget;
    expect(written.last_activity_at).not.toBe(start.last_activity_at);
    await setIdle("4", "pause");
    const planned = (await read("/readiness")).runtime_budget;
    expect(planned.idle_timeout_seconds).toBe(4);
    expect(planned.last_activity_at).toBe(written.last_activity_at);
    await page.getByRole("button", { name: "刷新", exact: true }).click();
    await expect.poll(async () => (await read()).state, { timeout: 12_000 }).toBe("PAUSED");
    const paused = await read("/readiness");
    expect(paused.hard_expiry.reason).toBe("idle_timeout_seconds");
    expect(paused.hard_expiry.idle_action).toBe("pause");
    expect(paused.runtime_budget.runtime_limit_at).toBeNull();
    await expect(page.getByText("空闲动作结果", { exact: true })).toBeVisible({ timeout: 10_000 });
    await page.getByRole("button", { name: "编辑运行与空闲策略" }).click();
    const disable = page.getByRole("dialog", { name: "保存运行与空闲策略" });
    await disable.getByLabel("空闲超时秒数").fill("");
    await disable.getByRole("button", { name: "保存运行与空闲策略" }).click();
    await expect(disable).not.toBeVisible();
    const still = (await read("/readiness")).runtime_budget;
    expect(still.idle_timeout_seconds).toBeNull();
    expect(still.running_elapsed_seconds).toBe(paused.runtime_budget.running_elapsed_seconds);

    await page.getByRole("button", { name: "恢复计算" }).click();
    await page.getByRole("dialog", { name: "恢复计算" }).getByRole("button", { name: "恢复计算" }).click();
    await expect.poll(async () => (await read()).state).toBe("RUNNING");
    const resumed = await read();
    const resumeBudget = (await read("/readiness")).runtime_budget;
    expect(resumed.provider_sandbox_id).toBe(original.provider_sandbox_id);
    expect(resumed.hard_expires_at).toBe(original.hard_expires_at);
    expect(resumeBudget.running_elapsed_seconds).toBeGreaterThanOrEqual(still.running_elapsed_seconds);
    expect(Date.parse(resumeBudget.runtime_limit_at)).toBeGreaterThan(Date.parse(start.runtime_limit_at));
    expect(Buffer.from((await read("/files?path=budget.txt")).content, "base64").toString()).toBe("persisted through resident pause\n");

    await expect(page.getByRole("button", { name: "执行命令", exact: true })).toBeVisible();
    await setIdle("4", "stop");
    await expect.poll(async () => (await read()).state, { timeout: 15_000 }).toBe("STOPPED");
    const stopped = await read("/readiness");
    expect(stopped.hard_expiry.reason).toBe("idle_timeout_seconds");
    expect(stopped.hard_expiry.idle_action).toBe("stop");
    expect(stopped.hard_expiry.state).toBe("STOPPED");
    expect((await request.get("/api/v1/projects/" + project_id, { headers })).status()).toBe(200);
  } finally {
    if (["RUNNING", "PAUSED", "UNKNOWN", "CLEANUP_FAILED", "HIBERNATED"].includes((await read()).state)) {
      await request.post("/api/v1" + path + "/kill", { headers: nonce(), data: {} });
    }
  }
});
