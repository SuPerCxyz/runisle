import { generateKeyPairSync, randomUUID, sign } from "node:crypto";
import { readFile } from "node:fs/promises";
import { test, expect } from "@playwright/test";

test("link an issuer-signed application, revoke the key and keep the project intact", async ({ page, request }) => {
  const admin = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  if (!admin) throw new Error("Requires an isolated console tenant.");
  const token = JSON.parse(await readFile(admin, "utf8")).token as string;
  const headers = { Authorization: "Bearer " + token, "Idempotency-Key": randomUUID() };
  const user = await (await request.get("/api/v1/me", { headers })).json();
  const project = await (await request.post("/api/v1/projects", { headers, data: { name: "Test application", project_kind: "target_only" } })).json();
  const path = "/projects/" + project.project_id;
  const issuer = "demo-" + randomUUID();
  const key = generateKeyPairSync("ed25519");
  const button = (name: string) => page.getByRole("button", { name, exact: true });
  async function visit(path: string) {
    await page.goto(path);
    await page.getByLabel("API Key").fill(token);
    await button("登录").click();
  }
  await visit("/settings");
  await button("登记签发方").click();
  const dialog = page.getByRole("dialog");
  await dialog.getByLabel("签发命名空间").fill(issuer);
  await dialog.getByLabel("Ed25519 公钥").fill(key.publicKey.export({ format: "jwk" }).x!);
  await dialog.getByLabel("公钥到期时间").fill(new Date(Date.now() + 3 * 86400_000).toISOString().slice(0, 16));
  const pending = page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith("/application-issuers"));
  await dialog.getByRole("button", { name: "登记签发方" }).click();
  const response = await pending;
  expect(response.status()).toBe(201);
  const registered = await response.json();
  await expect(page.getByText(registered.issuer_id, { exact: true })).toBeVisible();
  await visit(path);
  const now = Math.floor(Date.now() / 1000);
  const statement = {
    audience: "runisle.project-identity/v1", purpose: "bind_external_application",
    tenant_id: user.tenant_id, user_id: user.user_id, project_id: project.project_id,
    project_version: project.version, namespace: issuer, issuer_id: registered.issuer_id,
    application_id: "synthetic-41", nonce: randomUUID(), issued_at: now - 1, bind_before: now + 90, expires_at: now + 3600,
  };
  const signature = sign(null, Buffer.from(JSON.stringify(statement)), key.privateKey).toString("base64url");
  await button("关联外部应用").click();
  const file = dialog.getByLabel("应用声明文件");
  await file.setInputFiles({ name: "statement.json", mimeType: "application/json", buffer: Buffer.from(JSON.stringify({ statement, signature })) });
  const certificate = page.waitForResponse((r) => r.url().endsWith("/application-proofs"));
  await dialog.getByRole("button", { name: "验证并绑定应用" }).click();
  const proof = await certificate;
  expect(proof.status()).toBe(201);
  expect(proof.headers()["cache-control"]).toContain("no-store");
  expect((await proof.text()).includes(signature)).toBe(false);
  const line = page.getByRole("listitem").filter({ hasText: issuer });
  await expect(line).toContainText("已验证");
  expect((await page.content()).includes(signature)).toBe(false);
  await page.setViewportSize({ width: 390, height: 844 });
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  await visit("/settings");
  await line.getByRole("button", { name: "吊销公钥" }).click();
  await expect(dialog).toContainText("永久失效");
  await dialog.getByRole("button", { name: "吊销签发方公钥" }).click();
  await expect(line).toContainText("已吊销");
  await expect(line.getByRole("button", { name: "登记新公钥" })).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  await visit(path);
  await expect(line.getByRole("button", { name: "撤销身份" })).toHaveCount(0);
  await expect(line).toContainText("已撤销");
  const current = await (await request.get("/api/v1" + path, { headers })).json();
  expect(current.project_revision_manifest_id).toBe(project.project_revision_manifest_id);
  expect(current.identities.some((id: { issuer: string; verification: { state: string } }) => id.issuer === issuer && id.verification.state === "revoked")).toBe(true);
});
