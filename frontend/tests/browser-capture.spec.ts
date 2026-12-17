import { createHash } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("preview and download a verified browser log", async ({ page, request }) => {
  const project = process.env.RUNISLE_UI_TEST_REPORT_PROJECT;
  const run = process.env.RUNISLE_UI_TEST_REPORT_RUN;
  const file = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  test.skip(!project || !run || !file, "Requires a completed browser matrix and an authenticated console.");
  if (!file) throw new Error("Missing the isolated console credential file.");
  const { token } = JSON.parse(await readFile(file, "utf8")) as { token: string };
  const path = `/api/v1/test-runs/${run}/artifacts`;
  const list = await request.get(`${path}?project_id=${project}`, { headers: { Authorization: `Bearer ${token}` } });
  expect(list.ok()).toBe(true);
  const { items } = await list.json() as { items: { kind: string; artifact_id: string; sha256: string }[] };
  const trace = items.find(({ kind }) => kind === "trace");
  if (!trace) throw new Error("The verified run has no action timeline.");
  const log = items.find(({ kind }) => kind === "stdout");
  if (!log) throw new Error("The verified run has no browser console capture.");

  await page.goto(`/projects/${project}/test-runs/${run}`);
  await page.getByLabel("API Key").fill(token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  const traceRow = page.getByRole("listitem").filter({ hasText: trace.sha256 });
  const show = traceRow.getByRole("button", { name: "查看追踪" });
  await show.click();
  const timeline = page.getByRole("dialog", { name: "查看追踪" });
  const frame = timeline.locator("iframe");
  await expect(frame.contentFrame().getByRole("rowheader", { name: "click" })).toBeVisible();
  await expect(frame.contentFrame().getByText("1.0", { exact: true })).toBeVisible();
  await expect(frame.contentFrame().getByText("fixture-sensitive", { exact: false })).toHaveCount(0);
  expect(await frame.evaluate((node) => (node as HTMLIFrameElement).contentDocument === null)).toBe(true);
  await page.keyboard.press("Escape");
  await expect(timeline).not.toBeVisible();
  await page.route("**" + path + "/" + trace.artifact_id, (route) =>
    route.fulfill({ status: 200, contentType: "application/zip", body: "<script>throw 1</script>" }), { times: 1 });
  await show.click();
  await expect(timeline.getByRole("alert")).toBeVisible();
  await expect(frame).toHaveCount(0);
  await page.keyboard.press("Escape");
  const row = page.getByRole("listitem").filter({ hasText: log.sha256 });
  await row.getByRole("button", { name: "查看日志" }).click();
  const dialog = page.getByRole("dialog", { name: "浏览器控制台" });
  await expect(dialog.getByText("Browser fixture <button>Saved</button>", { exact: false })).toBeVisible();
  await expect(dialog.getByRole("button", { name: "Saved" })).toHaveCount(0);
  await page.keyboard.press("Escape");
  await expect(dialog).not.toBeVisible();

  await row.getByRole("button", { name: "下载", exact: true }).click();
  const download = page.waitForEvent("download");
  await page.getByRole("dialog", { name: "下载测试产物" }).getByRole("button", { name: "下载测试产物", exact: true }).click();
  const receipt = await download;
  expect(receipt.suggestedFilename()).toBe(`${log.artifact_id}.txt`);
  expect(createHash("sha256").update(await readFile(await receipt.path())).digest("hex")).toBe(log.sha256);

  // A later authorization failure must unmount the previously verified document.
  await show.click();
  await expect(frame).toBeVisible();
  await page.route("**" + path + "/" + trace.artifact_id, (route) => route.fulfill({
    status: 404, contentType: "application/json", json: { code: "NOT_FOUND", message: "Unavailable" },
  }), { times: 1 });
  await expect(timeline.getByRole("alert")).toBeVisible({ timeout: 8000 });
  await expect(frame).toHaveCount(0);
  await page.keyboard.press("Escape");

  // Bound the decoded size independently of compressed size and file digest.
  const response = await request.get(path + "/" + trace.artifact_id, { headers: { Authorization: `Bearer ${token}` } });
  expect(response.ok()).toBe(true);
  const oversized = await response.body();
  const directory = oversized.length - 79;
  oversized.writeUInt32LE(8 * 1024 * 1024 + 1, directory + 24);
  oversized.writeUInt32LE(8 * 1024 * 1024 + 1, directory - 4);
  const oversizedDigest = createHash("sha256").update(oversized).digest("hex");
  await page.route("**" + path + "?*", async (route) => {
    const response = await route.fetch();
    const meta = await response.json();
    for (const item of meta.items) {
      if (item.artifact_id === trace.artifact_id) item.sha256 = oversizedDigest;
      if (item.artifact_id === log.artifact_id) item.expires_at = new Date(Date.now() + 60_000).toISOString();
    }
    await route.fulfill({ response, json: meta });
  });
  await page.route("**" + path + "/" + trace.artifact_id, (route) =>
    route.fulfill({ status: 200, contentType: "application/zip", body: oversized }), { times: 1 });
  await page.clock.install();
  await page.reload();
  await page.getByLabel("API Key").fill(token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await page.getByRole("listitem").filter({ hasText: oversizedDigest }).getByRole("button", { name: "查看追踪" }).click();
  await expect(timeline.getByRole("alert")).toBeVisible();
  await expect(frame).toHaveCount(0);
  await page.keyboard.press("Escape");
  await row.getByRole("button", { name: "查看日志" }).click();
  await expect(dialog.getByText("Browser fixture", { exact: false })).toBeVisible();
  await page.clock.fastForward(75_000);
  await expect(dialog).not.toBeVisible();
  await expect(row.getByRole("button")).toHaveCount(0);
});
