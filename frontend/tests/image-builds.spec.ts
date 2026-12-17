import { readFile } from "node:fs/promises";
import { expect, test } from "@playwright/test";

for (const path of ["/templates", "/templates/retired"]) {
  test("retired template link opens only VM image management " + path, async ({ page }) => {
    const file = process.env.RUNISLE_UI_TEST_OUTSIDER_FILE;
    if (!file) throw new Error("A dedicated test tenant is required.");
    const token: string = JSON.parse(await readFile(file, "utf8")).token;
    const forbidden: string[] = [];
    page.on("request", (request) => {
      if (/\/(image-builds|image-build-recipes|vm-images\/builds)(\/|$)/.test(new URL(request.url()).pathname)) forbidden.push(request.method());
    });
    await page.goto(path);
    const switcher = page.getByRole("button", { name: "使用 API Key 登录", exact: true });
    await page.getByLabel("API Key", { exact: true }).or(switcher).first().waitFor();
    if (await switcher.isVisible()) await switcher.click();
    await page.locator('input[name="key"]').fill(token);
    await page.getByRole("button", { name: "登录", exact: true }).click();
    await expect(page).toHaveURL(/\/image-catalog\?view=vm$/);
    await expect(page.getByRole("heading", { name: "镜像目录" })).toBeVisible();
    await expect(page.locator('a[href^="/templates"]')).toHaveCount(0);
    await page.setViewportSize({ width: 390, height: 844 });
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390);
    expect(forbidden).toEqual([]);
  });
}
