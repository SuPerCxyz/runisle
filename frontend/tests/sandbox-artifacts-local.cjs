// Simulated edge cases against the production bundle. No network or real credentials.
const assert = require("node:assert/strict");
const crypto = require("node:crypto");
const { resolve } = require("node:path");
const { chromium, expect } = require("@playwright/test");
const origin = "https://console.invalid", dist = resolve(process.env.RUNISLE_UI_DIST || __dirname + "/../dist");
const api = "/api/v1/sandbox-artifacts";
const GIB = 1024 ** 3;
const sha = bytes => crypto.createHash("sha256").update(bytes).digest("hex");
const sample = Buffer.from("160\n");
const maximum = Buffer.alloc(8 * 1024 * 1024, 11);
const large = Buffer.alloc(9 * 1024 * 1024, 13);
const buffers = {
  empty: Buffer.alloc(0), maximum, large, bad: sample, oversize: sample, digest: sample,
  deleteerr: sample, quotaerr: sample, forbidden: sample, revoked: sample, expired: sample, nodate: sample, unsafe: sample,
};
const page1 = ["empty", "maximum", "large", "giant", "bad", "oversize", "digest", "deleteerr", "quotaerr", "forbidden"];
const page2 = ["revoked", "expired", "nodate", "unsafe"];
const removed = new Set();
let browser, error, downloads = 0, usageCalls = 0, downloadRequests = 0, delayDelete = false, stage = "start";
const usage = { used_bytes: 8 * GIB, reserved_bytes: 1 * GIB, quota_bytes: 10 * GIB };
const item = id => {
  const base = {
    artifact_id: id,
    filename: id === "unsafe" ? "../con" : id === "giant" ? "giant.bin" : id + ".txt",
    size_bytes: id === "giant" ? 2 * GIB : buffers[id].length,
    sha256: sha(id === "giant" ? sample : buffers[id]),
    sandbox_id: "retired", project_id: "project", created_at: new Date().toISOString(),
  };
  if (id === "empty" || id === "giant") return { ...base, expires_at: null };
  if (id === "nodate") return base;
  return { ...base, expires_at: new Date(Date.now() + 3600000).toISOString() };
};
const button = (p, name) => p.getByRole("button", { name, exact: true });

async function route(r) {
  const req = r.request(), url = new URL(req.url()), p = url.pathname, method = req.method();
  const ok = (json, status = 200) => r.fulfill({ json, status });
  assert.equal(url.origin, origin);
  if (/^\/assets\/[a-zA-Z0-9_-]+\.(js|css)$/.test(p)) return r.fulfill({ path: dist + p });
  if (p === "/sandboxes" || p === "/sandboxes/retired") return r.fulfill({ path: dist + "/index.html" });
  if (p === "/api/v1/auth/session") return ok({ user_id: "user", tenant_id: "tenant", role: "member", username: "local", csrf_token: "local",
    must_change_password: false, expires_at: new Date(Date.now() + 3600000).toISOString() });
  if (p === "/api/v1/tenants/tenant") return ok({ name: "Demo" });
  if (["/api/v1/projects", "/api/v1/sandboxes", "/api/v1/runtime-providers", "/api/v1/vm-images"].includes(p)) return ok({ items: [], next_cursor: null, available: true });
  if (p === "/api/v1/sandboxes/retired") return ok({ sandbox_id: "retired", project_id: "project", workspace_ids: [], state: "DELETED",
    provider_kind: "native_firecracker", template_revision_id: "vmimg_test", runtime_instance_id: "runtime", hard_expires_at: new Date().toISOString() });
  if (p === "/api/v1/sandboxes/retired/readiness") return ok({ desired_state: "DELETED", guest_agent_ready: false });
  if (["events", "snapshots"].some(s => p === "/api/v1/sandboxes/retired/" + s)) return ok({ items: [], next_cursor: null });
  assert(p.startsWith(api));
  const headers = await req.allHeaders();
  assert(headers["x-runisle-console"] === "1" && headers["x-csrf-token"] === "local" && !headers.authorization);
  if (p === api + "/usage") {
    assert.equal(method, "GET");
    usageCalls++;
    return ok(usage);
  }
  if (p === api) {
    assert.equal(method, "GET");
    if (url.searchParams.has("sandbox_id")) {
      assert.equal(url.searchParams.get("sandbox_id"), "retired");
      // Simulate a fast client clock. The server still lists the file and permits download.
      const skewed = { ...item("empty"), expires_at: new Date(Date.now() - 1000).toISOString() };
      return ok({ items: [skewed], next_cursor: null });
    }
    const cursor = url.searchParams.get("cursor");
    const ids = cursor === "page2" ? page2 : page1;
    const items = ids.filter(id => !removed.has(id)).map(item);
    return ok({ items, next_cursor: cursor === "page2" ? null : (page2.some(id => !removed.has(id)) ? "page2" : null) });
  }
  const del = p.match(new RegExp("^" + api + "/([a-z]+)$"));
  if (del && method === "DELETE") {
    const id = del[1];
    assert(headers["idempotency-key"]);
    assert(!headers["if-match"]);
    if (id === "deleteerr") return ok({ code: "ARTIFACT_UNVERIFIED", message: "unverified" }, 422);
    if (id === "quotaerr") return ok({ code: "ARTIFACT_QUOTA_EXCEEDED", message: "quota" }, 422);
    if (removed.has(id)) return ok({ artifact_id: id, deleted: true });
    if (delayDelete) {
      delayDelete = false;
      await new Promise(done => setTimeout(done, 400));
    }
    removed.add(id);
    if (buffers[id]) usage.used_bytes = Math.max(0, usage.used_bytes - buffers[id].length);
    return ok({ artifact_id: id, deleted: true });
  }
  const down = p.match(/\/([a-z]+)\/download$/);
  if (down && method === "GET") {
    const id = down[1];
    assert(buffers[id], "unexpected artifact download " + id);
    downloadRequests++;
    const rejected = { revoked: 404, forbidden: 403, expired: 410 }[id];
    if (rejected) {
      removed.add(id);
      return ok({ code: rejected === 403 ? "FORBIDDEN" : "NOT_FOUND" }, rejected);
    }
    const body = id === "bad" ? Buffer.from("161\n") : id === "oversize" ? Buffer.from("160\n!") : buffers[id];
    return r.fulfill({ body, contentType: "application/octet-stream", headers: {
      "Content-Disposition": "attachment",
      "Content-Digest": "sha-256=:" + Buffer.from(sha(id === "digest" ? Buffer.alloc(0) : buffers[id]), "hex").toString("base64") + ":",
    } });
  }
  throw Error("unexpected " + method + " " + p);
}

async function main() {
  assert(process.env.HOME.startsWith("/dev/shm/") && process.env.TMPDIR.startsWith("/dev/shm/"));
  browser = await chromium.launch({ args: ["--disable-background-networking", "--host-resolver-rules=MAP * ~NOTFOUND"] });
  const page = await browser.newPage({ viewport: { width: 390, height: 844 }, locale: "zh-CN", serviceWorkers: "block", acceptDownloads: true });
  await page.addInitScript(() => {
    window.__saveEntries = [];
    window.__pickerCancel = false;
    window.showSaveFilePicker = async (options) => {
      if (window.__pickerCancel) throw new DOMException("cancelled", "AbortError");
      const entry = { name: options?.suggestedName ?? "", chunks: [], closed: false, aborted: false, size: 0, digest: "" };
      window.__saveEntries.push(entry);
      return { createWritable: async () => ({
        write: async (chunk) => {
          const bytes = chunk instanceof Uint8Array ? chunk : new Uint8Array(chunk);
          entry.chunks.push(new Uint8Array(bytes));
        },
        close: async () => {
          const blob = new Blob(entry.chunks);
          const buffer = await blob.arrayBuffer();
          const digest = await crypto.subtle.digest("SHA-256", buffer);
          entry.size = blob.size;
          entry.digest = Array.from(new Uint8Array(digest), byte => byte.toString(16).padStart(2, "0")).join("");
          entry.chunks = [];
          entry.closed = true;
        },
        abort: async () => { entry.aborted = true; entry.chunks = []; },
      }) };
    };
  });
  await page.route("**/*", r => route(r).catch(e => { error = e; return r.abort(); }));
  page.setDefaultTimeout(12000);
  page.on("pageerror", e => { error = e; });
  page.on("download", () => downloads++);
  await page.goto(origin + "/sandboxes");
  await page.getByRole("link", { name: "我的产物" }).click();
  const main = page.locator("main");
  const row = name => main.getByRole("listitem").filter({ hasText: name });
  const usageBar = main.locator('[role="status"][aria-label="账户产物空间"]');
  await expect(main).toContainText("maximum.txt");
  await expect(usageBar).toContainText("已使用");
  await expect(usageBar).toContainText("8 GiB");
  await expect(usageBar).toContainText("10 GiB");
  await expect(usageBar).toContainText("进行中预留");
  await expect(usageBar).toContainText("1 GiB");
  await expect(row("empty.txt")).toContainText("长期保存");
  await expect(row("giant.bin")).toContainText("2 GiB");
  await expect(row("giant.bin")).toContainText("长期保存");
  await expect(row("maximum.txt")).toContainText("到期于");
  assert(await page.evaluate(() => document.documentElement.scrollWidth <= innerWidth + 1));
  assert(usageCalls >= 1);

  const waitToastsGone = async () => {
    await page.mouse.move(0, 0);
    await expect(page.locator("[data-sonner-toast]")).toHaveCount(0, { timeout: 10000 });
  };
  const saveEntries = () => page.evaluate(() => window.__saveEntries.map(({ name, closed, aborted, size, digest }) => ({ name, closed, aborted, size, digest })));
  const waitSaveSettled = async (count) => {
    await expect.poll(async () => {
      const entries = await saveEntries();
      return entries.length >= count && (entries[count - 1].closed || entries[count - 1].aborted);
    }).toBe(true);
    return (await saveEntries())[count - 1];
  };
  async function acceptStream(id, name, expected) {
    stage = "stream-" + id;
    const target = row(name);
    const before = (await saveEntries()).length;
    await button(target, "下载").click();
    const entry = await waitSaveSettled(before + 1);
    assert.equal(entry.name, name);
    assert.equal(entry.aborted, false);
    assert.equal(entry.closed, true);
    assert.equal(entry.size, expected.length);
    assert.equal(entry.digest, sha(expected));
    await expect(page.getByText("校验通过，文件已保存", { exact: true })).toBeVisible();
    await expect(button(target, "下载")).toBeEnabled();
    await waitToastsGone();
  }

  // Modern Chromium path: File System Access streaming writes and incremental verification.
  await acceptStream("empty", "empty.txt", buffers.empty);
  await acceptStream("maximum", "maximum.txt", maximum);
  await acceptStream("large", "large.txt", large);
  assert.equal(downloads, 0);

  // User cancelling the save picker is silent and does not leave the row busy.
  stage = "cancel";
  const beforeCancel = (await saveEntries()).length;
  await page.evaluate(() => { window.__pickerCancel = true; });
  await button(row("maximum.txt"), "下载").click();
  await expect(button(row("maximum.txt"), "下载")).toBeEnabled();
  assert.equal((await saveEntries()).length, beforeCancel);
  assert.equal(await row("maximum.txt").getByRole("alert").count(), 0);
  await page.evaluate(() => { window.__pickerCancel = false; });

  for (const id of ["digest", "bad", "oversize"]) {
    stage = id;
    const target = row(id + ".txt");
    const before = (await saveEntries()).length;
    await button(target, "下载").click();
    await expect(target.getByRole("alert")).toContainText("无法验证");
    const entry = await waitSaveSettled(before + 1);
    assert.equal(entry.aborted, true);
    assert.equal(entry.closed, false);
  }

  // Delete errors map to friendly messages without removing the row.
  for (const [id, text] of [["deleteerr", "无法验证产物完整性"], ["quotaerr", "账户产物空间不足"]]) {
    stage = "delete-error-" + id;
    const target = row(id + ".txt");
    await button(target, "删除").click();
    const dialog = page.getByRole("dialog");
    await expect(dialog).toContainText("永久删除");
    await expect(dialog).toContainText("释放账户产物空间");
    await button(dialog, "删除产物").click();
    await expect(dialog.getByRole("alert")).toContainText(text);
    await button(dialog, "取消").click();
    await expect(dialog).toBeHidden();
  }

  // A 403 download marks the item unavailable and refreshes list + usage.
  stage = "forbidden";
  const beforeForbidden = (await saveEntries()).length;
  const usageBeforeForbidden = usageCalls;
  const [forbiddenRefresh] = await Promise.all([
    page.waitForResponse(r => new URL(r.url()).pathname === api),
    button(row("forbidden.txt"), "下载").click(),
  ]);
  assert(forbiddenRefresh.ok());
  await expect(main).toContainText("已删除或不可访问");
  await expect(row("forbidden.txt")).toHaveCount(0);
  await expect.poll(() => usageCalls).toBeGreaterThan(usageBeforeForbidden);
  const forbiddenEntry = await waitSaveSettled(beforeForbidden + 1);
  assert.equal(forbiddenEntry.aborted, true);

  // Page two covers 404/410, missing expires_at and sanitized filename.
  stage = "page2";
  await button(main, "下一页").click();
  await expect(main).toContainText("nodate.txt");
  await expect(row("nodate.txt")).toContainText("长期保存");
  for (const id of ["revoked", "expired"]) {
    stage = "gone-" + id;
    const before = (await saveEntries()).length;
    const [refresh] = await Promise.all([
      page.waitForResponse(r => new URL(r.url()).pathname === api),
      button(row(id + ".txt"), "下载").click(),
    ]);
    assert(refresh.ok());
    assert(!(await refresh.json()).items.some(x => x.artifact_id === id));
    await expect(main).toContainText("已删除或不可访问");
    await expect(row(id + ".txt")).toHaveCount(0);
    const entry = await waitSaveSettled(before + 1);
    assert.equal(entry.aborted, true);
  }
  await acceptStream("unsafe", "artifact.bin", sample);
  await button(main, "上一页").click();
  await expect(main).toContainText("empty.txt");

  // Successful delete: pending state is disabled, list + usage refresh, quota released.
  stage = "delete-success";
  const usageBeforeDelete = usageCalls;
  delayDelete = true;
  const deleteRow = row("maximum.txt");
  await button(deleteRow, "删除").click();
  const deleteDialog = page.getByRole("dialog");
  await expect(deleteDialog).toContainText("maximum.txt");
  const deleteResponse = page.waitForResponse(r => r.request().method() === "DELETE" && new URL(r.url()).pathname === api + "/maximum");
  await button(deleteDialog, "删除产物").click();
  await expect(button(deleteDialog, "处理中")).toBeDisabled();
  assert((await deleteResponse).ok());
  await expect(deleteDialog).toBeHidden();
  await expect(deleteRow).toHaveCount(0);
  await waitToastsGone();
  await expect.poll(() => usageCalls).toBeGreaterThan(usageBeforeDelete);
  await expect(usageBar).toContainText("7.99 GiB");
  await expect(usageBar).toContainText("1 GiB");

  // Unsupported browser: ≤8 MiB Blob fallback still works; large file gives explicit guidance.
  stage = "fallback";
  await page.evaluate(() => { window.showSaveFilePicker = undefined; });
  const downloadsBeforeFallback = downloads;
  const [fallbackDownload] = await Promise.all([
    page.waitForEvent("download"),
    button(row("deleteerr.txt"), "下载").click(),
  ]);
  assert.equal(fallbackDownload.suggestedFilename(), "deleteerr.txt");
  const stream = await fallbackDownload.createReadStream(), hash = crypto.createHash("sha256");
  for await (const data of stream) hash.update(data);
  assert.equal(hash.digest("hex"), sha(sample));
  await fallbackDownload.delete();
  assert.equal(downloads, downloadsBeforeFallback + 1);
  await waitToastsGone();
  const requestsBeforeLarge = downloadRequests;
  await button(row("large.txt"), "下载").click();
  await expect(row("large.txt").getByRole("alert")).toContainText("此浏览器不支持大文件流式保存");
  assert.equal(downloads, downloadsBeforeFallback + 1);
  assert.equal(downloadRequests, requestsBeforeLarge);

  // Details view at 1440px, English/dark, clock skew still listed and downloadable.
  stage = "details";
  await page.setViewportSize({ width: 1440, height: 900 });
  await page.evaluate(() => { localStorage.setItem("runisle.language", "en"); localStorage.setItem("runisle.theme", "dark"); });
  await page.goto(origin + "/sandboxes/retired");
  await page.evaluate(() => { window.showSaveFilePicker = undefined; });
  await expect(main).toContainText("Exported artifacts");
  await expect(main).toContainText("empty.txt");
  await expect(main).not.toContainText("maximum.txt");
  await expect(main.locator('[role="status"][aria-label="Account artifact storage"]')).toContainText("Used");
  await expect(button(main, "Download")).toHaveCount(1);
  const [skewed] = await Promise.all([page.waitForEvent("download"), button(main, "Download").click()]);
  assert.equal(skewed.suggestedFilename(), "empty.txt");
  await skewed.delete();
  assert.equal(downloads, 2);
  if (error) throw error;
  console.log("PASS simulated", browser.version(), "390px usage/permanent/large streaming/delete, fallback, pager, CSRF, integrity, 1440px details");
}
main().catch(e => { console.error(stage, error || e); process.exitCode = 1; }).finally(() => browser?.close());
