import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

test("open a remote workspace with one approved branch per source", async ({ page, request }) => {
  const file = process.env.RUNISLE_FETCH_FIXTURE;
  test.skip(!file, "Run the isolated TestPostgresRepositoryFetchConsole fixture.");
  const { token, project, repos, heads } = JSON.parse(await readFile(file!, "utf8")) as {
    token: string; project: string; repos: string[]; heads: string[];
  };
  const errors: string[] = [];
  page.on("pageerror", (err) => errors.push(err.message));
  await page.setViewportSize({ width: 390, height: 844 });
  await page.goto("/projects/" + project);
  await page.getByLabel("API Key").fill(token);
  await page.getByRole("button", { name: "登录", exact: true }).click();
  await page.getByRole("link", { name: "查看项目会话" }).click();
  await page.getByLabel("恢复方式").selectOption("new_from_remote_ref");
  const submit = page.getByRole("button", { name: "开启会话", exact: true });
  await page.getByLabel("Git 引用 · item0").fill("refs/heads/main");
  await expect(submit).toBeDisabled();
  const other = page.getByLabel("Git 引用 · item1");
  await other.fill("private");
  await submit.click();
  await expect(page.getByRole("alert")).toContainText("CREDENTIAL_UNAVAILABLE");
  await expect(page.getByLabel("Git 引用 · item0")).toHaveValue("refs/heads/main");
  await other.fill("main");
  expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true);
  const opened = page.waitForResponse(r => r.url().endsWith("/sessions/open") && r.request().method() === "POST");
  await submit.click();
  const response = await opened;
  expect(response.status()).toBe(200);
  expect(response.request().postDataJSON().baseline.source_refs).toEqual(repos.map((id, i) => ({
    source_id: id, repository_id: id, remote_ref: i ? "main" : "refs/heads/main",
  })));
  await expect(page.getByRole("heading", { name: "会话详情" })).toBeVisible();
  await expect(page.getByText("需要选择环境", { exact: true })).toBeVisible();
  const [id] = (await response.json()).workspace_ids;
  await expect(page.getByRole("link", { name: id })).toBeVisible();
  const read = await request.get("/api/v1/workspaces/" + id, { headers: { Authorization: "Bearer " + token } });
  expect(read.status()).toBe(200);
  const git = (await read.json()).git_repositories;
  expect(git).toHaveLength(2);
  for (const [i, repo] of repos.entries()) {
    expect(git).toContainEqual(expect.objectContaining({ repository_id: repo, head_oid: heads[i], branch_ref: "refs/heads/main" }));
  }
  expect(errors).toEqual([]);
});
