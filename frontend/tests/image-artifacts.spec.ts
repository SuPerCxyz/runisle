import { randomUUID } from "node:crypto";
import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("inspect protected historical artifacts for OCI, Native and E2B", async ({ page, request }, info) => {
  const { token } = JSON.parse(await readFile(process.env.RUNISLE_UI_TEST_ADMIN_FILE!, "utf8"));
  const { token: outsider } = JSON.parse(await readFile(process.env.RUNISLE_UI_TEST_OUTSIDER_FILE!, "utf8"));
  const headers = { Authorization: "Bearer " + token };
  const cases: { kind: string; fields: [label: string, key: string, value: string][] }[] = [
    { kind: "oci", fields: [
      ["镜像引用", "image_ref", "example.invalid/build/go"],
      ["OCI 镜像摘要", "image_digest", "sha256:" + "a".repeat(64)],
    ] },
    { kind: "firecracker", fields: [
      ["根盘摘要", "rootfs_digest", "sha256:" + "b".repeat(64)],
      ["内核摘要", "kernel_digest", "sha256:" + "c".repeat(64)],
      ["Guest Agent 摘要", "guest_agent_digest", "sha256:" + "d".repeat(64)],
      ["Firecracker 版本", "firecracker_version", "v1.16.2"],
    ] },
    { kind: "e2b_build", fields: [
      ["模板 ID", "template_id", "example-template"],
      ["构建 ID", "build_id", randomUUID()],
      ["运行实例 ID", "runtime_instance_id", "example-instance"],
    ] },
  ];
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/image-catalog");
  await page.getByRole("button", { name: "使用 API Key 登录", exact: true }).click();
  await page.locator('input[name="key"]').fill(token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  for (const item of cases) {
    const name = item.kind + "-" + randomUUID().slice(0, 8);
    await expect(page.getByRole("button", { name: "登记镜像" })).toHaveCount(0);
    // Seed only this disposable tenant through the retained non-console API.
    const response = await request.post("/api/v1/image-catalog", {
      headers: { ...headers, "Idempotency-Key": randomUUID() },
      data: {
        name, tags: ["catalog-ui", "lang"], declared_capabilities: [],
        artifact: { kind: item.kind, ...Object.fromEntries(item.fields.map(([, key, value]) => [key, value])) },
        platform: { os: "linux", architecture: "amd64", distribution: "Rocky Linux", distribution_version: "10.3", libc: "glibc" },
      },
    });
    expect(response.status()).toBe(201);
    const id = (await response.json()).current_template_revision_id;
    await page.getByRole("button", { name: "刷新镜像目录" }).click();
    await page.getByRole("searchbox", { name: "搜索镜像" }).fill(name);
    await page.getByRole("link", { name, exact: true }).click();
    await expect(page.getByRole("button", { name: "删除镜像" })).toHaveCount(0);
    await expect(page.getByText(/文件不由镜像服务管理/)).toBeVisible();
    const url = "/api/v1/image-catalog/" + id;
    const saved = await request.get(url, { headers });
    expect(saved.status()).toBe(200);
    const image = await saved.json();
    expect(image.tags).toEqual(["catalog-ui", "lang"]);
    const revision = image.revisions.find((r: { template_revision_id: string }) => r.template_revision_id === id);
    expect(revision.verification_state).toBe("unverified");
    expect(revision.artifact).toEqual({ kind: item.kind, ...Object.fromEntries(item.fields.map(([, key, value]) => [key, value])) });
    await expect(page.getByText("未验证", { exact: true })).toBeVisible();
    for (const [, key] of item.fields) await expect(page.getByText(revision.artifact[key], { exact: true })).toBeVisible();
    expect((await request.get(url, { headers: { Authorization: "Bearer " + outsider } })).status()).toBe(404);
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
    if (item.kind === "firecracker") {
      expect(revision.platform).toMatchObject({ os: "linux", architecture: "amd64", distribution: "Rocky Linux", distribution_version: "10.3", libc: "glibc" });
      await expect(page.getByText("10.3", { exact: true })).toBeVisible();
      await page.screenshot({ path: info.outputPath("image-artifact-mobile.png"), fullPage: true });
    }
    if (item.kind === "oci") {
      await page.getByRole("button", { name: "禁用镜像" }).click();
      await page.getByRole("dialog").getByRole("button", { name: "变更镜像状态" }).click();
      await expect(page.getByRole("button", { name: "启用镜像" })).toBeVisible();
      expect((await (await request.get(url, { headers })).json()).catalog_status).toBe("disabled");
    }
    await page.getByRole("main").getByRole("link", { name: "镜像目录", exact: true }).click();
    await page.getByRole("searchbox", { name: "搜索镜像" }).fill(name);
    await expect(page.getByRole("link", { name, exact: true })).toBeVisible();
  }
  const subject = await request.post("/api/v1/users", { headers: { ...headers, "Idempotency-Key": randomUUID() }, data: { name: "Catalog reader", role: "viewer" } });
  expect(subject.status()).toBe(201);
  const credential = await request.post("/api/v1/api-keys", { headers: { ...headers, "Idempotency-Key": randomUUID() }, data: {
    user_id: (await subject.json()).user_id, name: "catalog-reader", expires_at: new Date(Date.now() + 60_000).toISOString(),
  } });
  expect(credential.status()).toBe(201);
  const viewer = (await credential.json()).token;
  await page.reload();
  await page.getByRole("button", { name: "使用 API Key 登录", exact: true }).click();
  await page.locator('input[name="key"]').fill(viewer);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await expect(page.getByRole("heading", { name: "镜像目录", exact: true })).toBeVisible();
  await expect(page.getByRole("button", { name: "登记镜像" })).toHaveCount(0);
  const denied = await request.post("/api/v1/image-catalog", { headers: { Authorization: "Bearer " + viewer, "Idempotency-Key": randomUUID() }, data: {
    name: "Viewer registration", artifact: { kind: "oci", image_ref: "example.invalid/viewer", image_digest: "sha256:" + "e".repeat(64) },
    platform: { os: "linux", architecture: "amd64" }, declared_capabilities: [],
  } });
  expect(denied.status()).toBe(403);
});
