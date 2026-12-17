import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: "./tests",
  timeout: 45_000,
  workers: 1,
  use: {
    baseURL: process.env.RUNISLE_UI_TEST_URL ?? "http://127.0.0.1:4173",
    viewport: { width: 1440, height: 900 },
  },
});
