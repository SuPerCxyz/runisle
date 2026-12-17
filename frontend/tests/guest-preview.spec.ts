import { expect, test } from "@playwright/test";

test("retired Guest preview paths never serve the console or a port ticket", async ({ request }) => {
  for (const path of ["/ports", "/preview", "/preview/pre-v4", "/api/v1/sandboxes/fixture/port-mappings"]) {
    const response = await request.get(path, { maxRedirects: 0 });
    expect(response.status()).toBe(410);
    expect(await response.text()).toContain("FEATURE_DISABLED");
    expect(response.headers()["set-cookie"]).toBeUndefined();
    expect(response.headers().location).toBeUndefined();
  }
});
