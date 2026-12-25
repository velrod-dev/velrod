import { defineConfig, devices } from '@playwright/test'
import { address } from './lab/lab.ts'
import { admin } from './tests/people.ts'

const ci = !!process.env.CI
const asAdmin = { dependencies: ['setup'], use: { storageState: admin.storageState } }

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
    // The first admin and the cluster, which every other test needs
    { name: 'setup', testMatch: 'setup.ts' },
    // Ahead of the others, as it takes the longest
    { name: 'domains', testMatch: 'domains.spec.ts', ...asAdmin },
    { name: 'dashboard', testIgnore: ['domains.spec.ts', 'certificates.spec.ts'], ...asAdmin },
    // Once the others are done, as it restarts the API server they deploy to
    { name: 'certificates', testMatch: 'certificates.spec.ts', ...asAdmin, dependencies: ['domains', 'dashboard'] },
  ],
  webServer: {
    name: 'lab',
    command: 'node lab/start.ts',
    url: `https://${address}/readyz`,
    ignoreHTTPSErrors: true,
    // One that's kept running while writing tests
    reuseExistingServer: !ci,
    stdout: 'pipe',
    // The first run on a machine downloads every image
    timeout: 10 * 60_000,
    gracefulShutdown: { signal: 'SIGTERM', timeout: 60_000 },
  },
})
