import { generateKeyPairSync, randomUUID, sign } from "node:crypto";
import { readFile } from "node:fs/promises";
import { test, expect } from "@playwright/test";

test("find an authorized target-only project by manifest signature and by registered suite", async ({ page, request }) => {
  const admin = process.env.RUNISLE_UI_TEST_ADMIN_FILE;
  if (!admin) throw new Error("Requires an isolated console tenant.");
  const token = JSON.parse(await readFile(admin, "utf8")).token as string;
  const headers = { Authorization: "Bearer " + token, "Idempotency-Key": randomUUID() };
  const who = await (await request.get("/api/v1/me", { headers })).json();
  const project = await (await request.post("/api/v1/projects", { headers, data: { name: "Suite target", project_kind: "target_only" } })).json();
  const path = "/projects/" + project.project_id;
  const issuer = "suite-" + randomUUID();
  const key = generateKeyPairSync("ed25519");
  const button = (name: string) => page.getByRole("button", { name, exact: true });
  const dialog = page.getByRole("dialog");
  async function visit(path: string) {
    await page.goto(path);
    await page.getByLabel("API Key").fill(token);
    await button("登录").click();
  }
  async function download(label: string) {
    const saved = page.waitForEvent("download");
    await button(label).click();
    const file = await saved;
    const data = await readFile(await file.path());
    await file.delete();
    return data;
  }
  async function verify(buffer: Buffer, success: boolean) {
    await visit("/projects");
    await button("凭证明找回项目").click();
    await dialog.getByLabel("项目证明文件").setInputFiles({ name: "proof.json", mimeType: "application/json", buffer });
    await dialog.getByRole("button", { name: "验证项目证明" }).click();
    if (success) await expect(page).toHaveURL(new RegExp(path + "$"));
    else await expect(dialog).toContainText("未找到可访问的项目");
  }
  await visit("/settings");
  await button("登记套件注册表").click();
  await dialog.getByLabel("签发命名空间").fill(issuer);
  await dialog.getByLabel("Ed25519 公钥").fill(key.publicKey.export({ format: "jwk" }).x!);
  await dialog.getByLabel("公钥到期时间").fill(new Date(Date.now() + 3 * 86400_000).toISOString().slice(0, 16));
  const record = page.waitForResponse((r) => r.request().method() === "POST" && r.url().endsWith("/suite-issuers"));
  await dialog.getByRole("button", { name: "登记套件注册表" }).click();
  const registry = await (await record).json();
  await expect(page.getByText(registry.issuer_id, { exact: true })).toBeVisible();
  await visit(path);
  await button("签发清单证明").click();
  await dialog.getByLabel("证明到期时间").fill(new Date(Date.now() + 86400_000).toISOString().slice(0, 16));
  await dialog.getByRole("button", { name: "签发清单证明" }).click();
  const manifest = await download("下载清单证明");
  expect(JSON.parse(manifest.toString()).proof_ref.startsWith("mf1_")).toBe(true);
  await verify(manifest, true);
  const now = Math.floor(Date.now() / 1000);
  const statement = {
    audience: "runisle.project-identity/v1", purpose: "bind_test_suite",
    tenant_id: who.tenant_id, user_id: who.user_id, project_id: project.project_id, project_version: project.version + 1,
    namespace: issuer, issuer_id: registry.issuer_id, suite_id: "synthetic-suite-001", nonce: randomUUID(),
    issued_at: now - 1, bind_before: now + 90, expires_at: now + 3600,
  };
  const signature = sign(null, Buffer.from(JSON.stringify(statement)), key.privateKey).toString("base64url");
  await button("关联外部套件").click();
  await dialog.getByLabel("套件声明文件").setInputFiles({ name: "suite.json", mimeType: "application/json", buffer: Buffer.from(JSON.stringify({ statement, signature })) });
  await dialog.getByRole("button", { name: "验证并绑定套件" }).click();
  const suite = await download("下载套件证明");
  expect(suite.includes(signature) || suite.includes(statement.nonce) || suite.includes(statement.suite_id)).toBe(false);
  await verify(suite, true);
  await page.setViewportSize({ width: 390, height: 844 });
  await expect(button("下载套件证明")).toBeVisible();
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  const row = page.getByRole("listitem").filter({ has: button("下载清单证明") });
  await row.getByRole("button", { name: "撤销身份" }).click();
  await dialog.getByRole("button", { name: "撤销项目身份" }).click();
  await expect(button("下载清单证明")).toHaveCount(0);
  await verify(manifest, false);
  await visit("/settings");
  const reg = page.getByRole("listitem").filter({ hasText: issuer });
  await reg.getByRole("button", { name: "吊销公钥" }).click();
  await dialog.getByRole("button", { name: "吊销签发方公钥" }).click();
  await expect(reg).toContainText("已吊销");
  await verify(suite, false);
  const intact = await (await request.get("/api/v1" + path, { headers })).json();
  expect(intact.project_revision_manifest_id).toBe(project.project_revision_manifest_id);
});
