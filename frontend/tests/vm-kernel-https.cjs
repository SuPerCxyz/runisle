// Loaded by vm-images-https.cjs after login on the TLS-pinned, disposable loopback console.
// Use --pair=full or --pair=small with explicitly authorized local file inputs.
// --pair=fixture uses only small synthetic files and the public disposable root disk.
const { expect } = require("@playwright/test");
const { lstatSync, createReadStream } = require("node:fs");
const { createHash } = require("node:crypto");
const assert = require("node:assert/strict");
const MiB = 1024 * 1024;

async function digest(file) {
  const hash = createHash("sha256");
  for await (const data of createReadStream(file)) hash.update(data);
  return hash.digest("hex");
}

function controlledInput(file) {
  assert(file && file.startsWith("/") && !file.includes("/../"));
  const info = lstatSync(file);
  assert(info.isFile() && info.uid === process.getuid());
  return info.size;
}

function syntheticKernel() {
  // Header only, no executable payload. Passes the form hint but must fail host verification.
  const buffer = Buffer.alloc(MiB);
  buffer.set([0x7f, 69, 76, 70, 2, 1, 1]);
  buffer.writeUInt16LE(2, 16);
  buffer.writeUInt16LE(62, 18);
  return { name: "placeholder.elf", mimeType: "application/octet-stream", buffer };
}

module.exports = async ({
  page, pair, resumePair, baseName, dialog, field, button, mark, privateFile, receipt, state, create,
  confirm, capture, desktopOrPhone, images, owned, sent, startPause, release, disk, useKey, reenter,
}) => {
  const negative = pair === "fixture";
  const clean = ["clean", "platform"].includes(pair);
  const platform = pair === "platform";
  const expectedFailure = { dirty: "IMAGE_RUNTIME_DIR_NOT_EMPTY", identity: "IMAGE_IDENTITY_REJECTED" }[pair];
  const root = negative || clean ? disk : process.env.RUNISLE_UI_ROOT_DISK;
  const kernel = negative ? syntheticKernel() : process.env.RUNISLE_UI_KERNEL;
  const bytes = controlledInput(root);
  const kernelSize = platform ? 0 : negative ? MiB : controlledInput(kernel);
  if (expectedFailure) assert(bytes === 48 * MiB);
  const expected = negative ? null : {
    root: clean || expectedFailure ? await digest(root) : privateFile(pair === "full" ? "root.sha256" : "small.sha256"),
    kernel: privateFile("kernel.sha256"),
  };
  if (expected) {
    assert(Object.values(expected).every((value) => /^[a-f0-9]{64}$/.test(value)));
    assert(clean || expectedFailure ? bytes === 48 * MiB : pair === "full" ? bytes === 8192 * MiB : bytes === 2048 * MiB);
    if (!platform) assert(kernelSize >= MiB && kernelSize <= 128 * MiB);
    if (pair === "small") {
      mark("verify-authorized-inputs-before-selection");
      assert.equal(await digest(kernel), expected.kernel);
      assert.equal(await digest(root), expected.root);
    }
  }
  const panel = dialog(page);
  const diskField = field(panel, "根盘文件");
  const kernelField = field(panel, "内核文件");
  const trust = panel.locator("label", { hasText: "我确认此内核来源可信" }).getByRole("checkbox");
  const submit = button(panel, "上传并验证");
  const continuation = button(panel, "继续上传");
  const mode = panel.getByRole("combobox", { name: "内核来源" });
  const start = Date.now();
  const elapsed = () => Math.round((Date.now() - start) / 1000);
  let received = { root: 0, kernel: 0 };
  page.on("response", (res) => {
    const url = new URL(res.url());
    const part = url.searchParams.get("part");
    if (!res.ok() || res.request().method() !== "PUT" || !url.pathname.includes("/chunks/") || !["root", "kernel"].includes(part)) return;
    received[part]++;
    if (part === "root" && received.root % 128 === 0) console.log("received root blocks", received.root, "elapsed seconds", elapsed());
  });
  mark("paired-catalog");
  await page.locator("header [data-command-trigger]").click();
  await panel.getByRole("combobox").fill("/image-catalog");
  const list = await receipt(page, "GET", images, () => panel.getByRole("option").filter({ hasText: "镜像目录" }).click());
  assert(list.available);
  let image;
  if (!resumePair) {
    mark("select-files");
    await button(page, "导入虚拟机镜像").click();
    await field(panel, "镜像名称").fill(baseName);
    await field(panel, "用途").fill(baseName);
    await field(panel, "匹配偏好（逗号分隔）").fill(baseName);
    await expect(mode).toHaveText("平台内核");
    await expect(kernelField).toHaveCount(0);
    if (platform) {
      mark("platform-default");
      await diskField.setInputFiles(root);
      const base = await create(page, "imports", "上传并验证");
      assert(base.kernel_source === "platform" && !base.kernel);
      await page.waitForURL("**/image-catalog/" + base.template_revision_id + "?view=vm");
      await state(page, "已验证");
      const verified = await receipt(page, "GET", images + "/" + base.template_revision_id, () => button(page, "刷新").click());
      assert(verified.guest_kernel && verified.kernel_source === "platform" && !verified.kernel && verified.cold_boots === 2);
      assert(verified.kernel_sha256 && verified.source.sha256 === expected.root && received.root === 12 && received.kernel === 0);
      await expect(button(page, "发布镜像")).toBeEnabled({ timeout: 15000 });
      await page.locator("main").getByText("平台内核", { exact: true }).first().waitFor();
      await capture(page.getByText("版本与来源", { exact: true }).locator('xpath=ancestor::*[@data-slot="card"][1]'), "kernel-platform-verified");
      return;
    }
    await mode.click();
    await page.getByRole("option", { name: "自带内核", exact: true }).click();
    await diskField.setInputFiles(root);
    await expect(submit).toBeDisabled();
    if (negative) {
      await kernelField.setInputFiles({ ...kernel, buffer: Buffer.alloc(MiB) });
      await trust.click();
      await submit.click();
      await panel.getByText("IMAGE_KERNEL_INVALID", { exact: true }).waitFor();
      assert.equal(sent.size, 0);
    }
    await kernelField.setInputFiles(kernel);
    await expect(submit).toBeDisabled();
    await trust.click();
    await expect(submit).toBeEnabled();
    await desktopOrPhone(page);
    if (negative) {
      await page.setViewportSize({ width: 390, height: 844 });
      await desktopOrPhone(page);
      await page.setViewportSize({ width: 1440, height: 960 });
    } else {
      await page.setViewportSize({ width: 1440, height: 1480 });
      await capture(panel, "kernel-" + pair + "-selection");
    }
    mark("paired-import");
    const held = startPause();
    image = await create(page, "imports", "上传并验证");
    assert(image.name === baseName && image.kind === "base" && image.kernel_source === "uploaded" && image.chunk_size === 4 * MiB);
    assert(image.kernel.size_bytes === kernelSize && image.source.size_bytes === bytes);
    await Promise.race([held, page.waitForTimeout(120000).then(() => { throw Error("pause-timeout"); })]);
    await expect(panel.getByRole("progressbar", { name: "内核" })).toHaveAttribute("aria-valuenow", "100");
    await button(panel, "暂停上传").click();
    release();
    await button(panel, "查看修订").click();
    await page.waitForURL("**/image-catalog/" + image.template_revision_id + "?view=vm");
    await button(page, "继续上传").waitFor();
    assert(received.root === 1 && received.kernel === Math.ceil(kernelSize / image.chunk_size));
    mark("reload-after-pause");
    await page.reload();
    await reenter();
    if (useKey && !await button(page, "继续上传").isVisible()) {
      await page.locator("header [data-command-trigger]").waitFor();
      if (!page.url().includes(image.template_revision_id)) {
        await page.locator("header [data-command-trigger]").click();
        await panel.getByRole("combobox").fill("/image-catalog");
        await panel.getByRole("option").filter({ hasText: "镜像目录" }).click();
        await page.getByRole("link", { name: baseName + " · v1", exact: true }).click();
      }
    }
  } else {
    image = list.items.find((i) => i.name === baseName && i.kind === "base" && i.revision_number === 1);
    assert(image?.kernel_source === "uploaded" && image.kernel.size_bytes === kernelSize && image.source.size_bytes === bytes);
    owned.add(image.template_revision_id);
    await page.getByRole("link", { name: baseName + " · v1", exact: true }).click();
  }
  const path = images + "/" + image.template_revision_id;
  const inspect = () => receipt(page, "GET", path, () => button(page, "刷新").click());
  await page.getByRole("heading", { name: baseName, exact: true }).waitFor();
  const current = await inspect();
  assert(current.template_revision_id === image.template_revision_id && current.kernel_source === "uploaded");
  if (current.state === "uploading" && !current.actions.includes("complete")) {
    const rootRemaining = current.source.missing_chunks.length;
    const kernelRemaining = current.kernel.missing_chunks?.length ?? 0;
    console.log("server-remaining", rootRemaining, "root", kernelRemaining, "kernel");
    if (!resumePair) {
      assert.equal(rootRemaining, Math.ceil(bytes / image.chunk_size) - 1);
      assert.equal(kernelRemaining, 0);
      assert(current.source.chunk_sha256["0"] && current.kernel.chunk_sha256["0"]);
    }
    const previous = { ...received };
    if (!negative) await capture(page.getByText("版本与来源", { exact: true }).locator('xpath=ancestor::*[@data-slot="card"][1]'), "kernel-" + pair + "-paused");
    await button(page, "继续上传").click();
    await expect(mode).toBeDisabled();
    await expect(mode).toHaveText("自带内核");
    await diskField.setInputFiles(root);
    await expect(continuation).toBeDisabled();
    if (negative || clean) {
      mark("reject-different-kernel");
      await kernelField.evaluate((input, size) => {
        const header = new Uint8Array(64);
        header.set([0x7f, 69, 76, 70, 2, 1, 1]);
        header[16] = 2;
        header[18] = 62;
        const data = new DataTransfer();
        data.items.add(new File([header, new Uint8Array(size - 64)], "wrong-kernel.elf"));
        input.files = data.files;
        input.dispatchEvent(new Event("change", { bubbles: true }));
      }, kernelSize);
      await trust.click();
      await continuation.click();
      await panel.getByText("DIGEST_MISMATCH", { exact: true }).waitFor();
      assert.deepEqual(received, previous);
    }
    await kernelField.setInputFiles(kernel);
    await trust.click();
    mark("resume-original-files");

    const completed = page.waitForResponse((res) => new URL(res.url()).pathname === path + "/complete" &&
      res.request().method() === "POST", { timeout: 3600000 });
    const failure = panel.getByRole("alert").first().waitFor({ state: "visible", timeout: 3600000 })
      .then(() => { throw Error("unexpected-upload-alert"); });
    const [complete] = await Promise.all([Promise.race([completed, failure]), continuation.click()]);
    assert(complete.ok());
    await panel.waitFor({ state: "hidden" });
    assert.equal(received.root - previous.root, rootRemaining);
    assert.equal(received.kernel - previous.kernel, kernelRemaining);
    console.log("http-accepted", received.root, "root", received.kernel, "kernel", "elapsed seconds", elapsed());
  } else if (current.state === "uploading") {
    await confirm(page, "提交验证", path + "/complete");
  }
  if (negative) {
    mark("reject-malformed-kernel");
    await state(page, "失败");
    await expect(button(page, "发布镜像")).toHaveCount(0);
    await confirm(page, "取消任务", path + "/cancel");
    await state(page, "已取消");
    return;
  }
  mark("cold-boot-and-digests");
  await page.locator("main [role=status]").getByText(/^(已验证|已发布|失败)$/).first().waitFor({ timeout: 1200000 });
  const verified = await inspect();
  if (verified.state === "failed" && /^IMAGE_[A-Z_]+$/.test(verified.error_code)) console.log("verification-error", verified.error_code);
  if (pair === "small") {
    assert(verified.template_revision_id === image.template_revision_id && verified.kernel_source === "uploaded");
    assert(["failed", "verified"].includes(verified.state) && !verified.is_current);
    assert(verified.source.size_bytes === bytes && verified.kernel.size_bytes === kernelSize);
    const diskMatched = verified.source.sha256 === expected.root;
    const kernelMatched = verified.kernel.sha256 === expected.kernel;
    console.log("checking first-terminal", verified.state, "root-sha-match", diskMatched,
      "kernel-sha-match", kernelMatched, "elapsed seconds", elapsed());
    const card = page.getByText("版本与来源", { exact: true }).locator('xpath=ancestor::*[@data-slot="card"][1]');
    await capture(card, "kernel-small-" + verified.state);
    assert(diskMatched && kernelMatched);
    const main = page.locator("main");
    await main.getByText(expected.root, { exact: true }).first().waitFor();
    await main.getByText(expected.kernel, { exact: true }).first().waitFor();
    if (verified.state === "failed") {
      await card.getByText(/内核和根盘均已收齐/).waitFor();
      await card.getByText(verified.error_code, { exact: true }).waitFor();
      await expect(button(page, "发布镜像")).toHaveCount(0);
      assert(!verified.kernel_sha256 && !verified.guest_kernel && !verified.rootfs_sha256);
    } else {
      assert(verified.cold_boots === 2 && verified.guest_kernel && verified.kernel_sha256 === expected.kernel);
    }
    mark("end-without-publication");
    return;
  }
  if (expectedFailure) {
    mark("classify-and-cancel");
    assert(verified.state === "failed" && verified.error_code === expectedFailure);
    assert(verified.source.sha256 === expected.root && verified.kernel.sha256 === expected.kernel);
    assert(!verified.guest_kernel && !verified.kernel_sha256 && !verified.rootfs_sha256 && !verified.cold_boots);
    const card = page.getByText("版本与来源", { exact: true }).locator('xpath=ancestor::*[@data-slot="card"][1]');
    await card.getByText(/内核和根盘均已收齐/).waitFor();
    await card.getByText(expectedFailure, { exact: true }).waitFor();
    await card.getByText(expected.root, { exact: true }).first().waitFor();
    await card.getByText(expected.kernel, { exact: true }).first().waitFor();
    await card.getByText(/请新建修订/).waitFor();
    await expect(button(page, "发布镜像")).toHaveCount(0);
    await expect(button(card, "重试任务")).toBeEnabled({ timeout: 15000 });
    await capture(card, "kernel-" + pair + "-failed");
    const header = page.locator("header");
    await button(header, "切换至英文").click();
    await cardEnglish(page, expectedFailure);
    await button(header, "Switch to Chinese").click();
    const cancelled = await confirm(page, "取消任务", path + "/cancel");
    assert(cancelled.state === "cancelled");
    await state(page, "已取消");
    return;
  }
  assert(["verified", "published"].includes(verified.state));
  assert.equal(verified.kernel_source, "uploaded");
  assert.equal(verified.kernel_size_bytes, kernelSize);
  assert.equal(verified.kernel_sha256, expected.kernel);
  assert.equal(verified.kernel.sha256, expected.kernel);
  assert.equal(verified.source.sha256, expected.root);
  assert(verified.guest_kernel && verified.cold_boots === 2 && verified.rootfs_sha256 && verified.probe_sha256);
  const main = page.locator("main");
  await main.getByText(expected.kernel, { exact: true }).first().waitFor();
  await main.getByText(expected.root, { exact: true }).first().waitFor();
  await main.getByText(verified.guest_kernel, { exact: true }).first().waitFor();
  console.log("whole-file digests match, two cold boots; elapsed seconds", elapsed());
  if (pair === "clean") {
    await expect(button(page, "发布镜像")).toBeEnabled({timeout: 15000});
    await capture(page.getByText("版本与来源", { exact: true }).locator('xpath=ancestor::*[@data-slot="card"][1]'), "kernel-clean-verified");
    return;
  }
  if (verified.state === "verified") {
    const published = await confirm(page, "发布镜像", path + "/publish");
    assert(published.state === "published" && published.is_current && published.kernel_sha256 === expected.kernel);
  }
  await state(page, "已发布");
  await capture(page.getByText("版本与来源", { exact: true }).locator('xpath=ancestor::*[@data-slot="card"][1]'), "kernel-" + pair + "-published");
}

async function cardEnglish(page, expectedFailure) {
  const main = page.locator("main");
  await main.getByText(/Kernel and root disk received/).waitFor();
  await main.getByText(expectedFailure === "IMAGE_RUNTIME_DIR_NOT_EMPTY" ? /Runtime mount points/ : /SSH or cloud instance/).first().waitFor();
  await main.getByText(/Create a new revision to replace files/).waitFor();
}
