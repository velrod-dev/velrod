import { defineConfig, devices } from '@playwright/test'
import { signedIn } from './tests/people.ts'

const address = '127.0.0.1:8743'
const ci = !!process.env.CI

const asAdmin = { dependencies: ['setup'], use: { storageState: signedIn.admin } }

// https://playwright.dev/docs/test-configuration
export default defineConfig({
  testDir: 'tests',
  outputDir: 'results',
  // Each test makes a project of its own, so they run side by side, and mostly wait for the cluster
  fullyParallel: true,
  workers: 3,
  forbidOnly: ci,
  retries: ci ? 1 : 0,
  // A deploy pulls its image and waits for its replicas
  timeout: 2 * 60_000,
  expect: { timeout: 15_000 },
  globalTimeout: 20 * 60_000,
  reporter: [['list'], ['html', { outputFolder: 'report', open: 'never' }], ...(ci ? [['github'] as const] : [])],
  use: {
    ...devices['Desktop Chrome'],
    baseURL: `https://${address}`,
    // Velrod's certificate is its own
    ignoreHTTPSErrors: true,
    actionTimeout: 15_000,
    trace: 'retain-on-failure',
  },
  projects: [
    // The first admin and the cluster, which every other test needs. They can be made once, so there's no trying again
    { name: 'setup', testMatch: 'setup.ts', retries: 0 },
    // Nor at turning public traffic on, which starts first since it takes the longest
    { name: 'domains', testMatch: 'domains.spec.ts', retries: 0, ...asAdmin },
    { name: 'dashboard', testIgnore: 'domains.spec.ts', ...asAdmin },
  ],
  // Unless its variables name one that's running already, as while writing tests
  webServer: process.env.VELROD_SETUP_CODE
    ? undefined
    : {
        name: 'lab',
        command: 'node lab/start.ts',
        env: { VELROD_ADDR: address },
        wait: { stdout: /VELROD_SETUP_CODE=(?<velrod_setup_code>\S+) VELROD_CONTROL_PLANE=(?<velrod_control_plane>\S+)/ },
        stdout: 'pipe',
        // The first run on a machine downloads every image
        timeout: 10 * 60_000,
        gracefulShutdown: { signal: 'SIGTERM', timeout: 60_000 },
      },
})
