import { defineConfig, devices } from "@playwright/test";

const port = Number(process.env.SWEEPARR_E2E_PORT ?? "18945");
const baseURL = `http://127.0.0.1:${port}`;
const executablePath = process.env.PLAYWRIGHT_CHROMIUM_EXECUTABLE_PATH || undefined;

export default defineConfig({
  testDir: "./e2e",
  timeout: 45_000,
  expect: { timeout: 10_000 },
  fullyParallel: false,
  workers: 1,
  retries: process.env.CI ? 1 : 0,
  reporter: process.env.CI ? [["github"], ["list"]] : [["list"]],
  use: {
    baseURL,
    trace: "retain-on-failure",
    launchOptions: executablePath ? { executablePath } : undefined,
  },
  projects: [
    {
      name: "desktop",
      use: { ...devices["Desktop Chrome"], viewport: { width: 1440, height: 900 } },
    },
    {
      name: "tablet",
      use: { ...devices["Desktop Chrome"], viewport: { width: 768, height: 1024 } },
    },
    {
      name: "mobile",
      use: { ...devices["Desktop Chrome"], viewport: { width: 390, height: 844 }, isMobile: true, hasTouch: true },
    },
  ],
  webServer: {
    command: `bash -euo pipefail -c '
      cd ..
      tmp="$(mktemp -d)"
      trap "rm -rf \\"$tmp\\"" EXIT
      go build -o "$tmp/sweeparr" ./cmd/sweeparr
      SWEEPARR_PORT=${port} SWEEPARR_DATA_DIR="$tmp/data" SWEEPARR_DIRECT_HTTP=true exec "$tmp/sweeparr" --demo
    '`,
    url: `${baseURL}/healthz`,
    reuseExistingServer: !process.env.CI,
    timeout: 90_000,
  },
});
