import { defineConfig } from '@playwright/test'

// The browser tests run one real deployment in order, so they run serially
// in one worker: a second deployment beside the first starves both of CPU
// and their waits time out. The programs and websites are built once per
// run, by the global setup. The tests use the installed Chrome, not a
// downloaded browser.
export default defineConfig({
  testDir: 'e2e',
  globalSetup: './e2e/prepare.ts',
  workers: 1,
  fullyParallel: false,
  // A committed test.only would skip every other test and still pass; use -g to run one test.
  forbidOnly: true,
  // Tests drive a real deployment through several steps; 3 minutes bounds a hung one.
  timeout: 180_000,
  // An answer the page waits for arrives within seconds; 15 s allows a busy runner.
  expect: { timeout: 15_000 },
  reporter: [['list']],
  use: {
    channel: 'chrome',
    headless: true,
    // A click or fill that cannot happen in 15 s fails with its own message, not the test's limit.
    actionTimeout: 15_000,
    viewport: { width: 1280, height: 860 },
    // Kept only for a failing test, so its run can be replayed step by step.
    trace: 'retain-on-failure',
    screenshot: 'only-on-failure',
  },
})
