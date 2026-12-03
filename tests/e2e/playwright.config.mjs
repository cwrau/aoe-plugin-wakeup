import { defineConfig } from "@playwright/test";

export default defineConfig({
  testDir: ".",
  testMatch: "*.spec.mjs",
  timeout: 20000,
  reporter: "list",
  use: { browserName: "chromium", launchOptions: { args: ["--no-sandbox"] } },
});
