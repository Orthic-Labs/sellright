import { defineConfig, devices } from '@playwright/test';
import { ADMIN_PORT, ADMIN_URL, FAKES_PORT, FAKES_URL, API_URL } from './e2e-first-run/env.mjs';

/**
 * First run against the real engine: an installation that starts unclaimed and unpublished is taken to a published one in a
 * real browser. Nothing is stubbed in the browser. Separate from playwright.config.ts, whose installation is already
 * claimed: it has its own database (sellright_firstrun_e2e) and ports, and the spec starts, stops and restarts the engine
 * itself. Needs the built admin (`pnpm e2e:build`) and engine (`pnpm engine:build`), and E2E_DB_ADMIN_URL,
 * E2E_DATABASE_URL and E2E_APP_DATABASE_URL. Only the server and role of those URLs are used, not their database.
 */
export default defineConfig({
	testDir: './e2e-first-run',
	testMatch: '**/*.spec.ts',
	outputDir: './test-results/first-run',
	fullyParallel: false,
	forbidOnly: !!process.env.CI,
	retries: process.env.CI ? 1 : 0, // the steps are serial: a retry starts again on a new database
	workers: 1,
	reporter: process.env.CI ? [['github'], ['list']] : [['list']],
	timeout: 60_000,
	expect: { timeout: 8_000 },
	use: { baseURL: ADMIN_URL, trace: 'retain-on-failure', screenshot: 'only-on-failure', acceptDownloads: true },
	projects: [{ name: 'chromium', use: { ...devices['Desktop Chrome'] } }],
	webServer: [
		{
			command: 'node e2e-first-run/fakes.mjs',
			url: `${FAKES_URL}/health`,
			reuseExistingServer: false,
			gracefulShutdown: { signal: 'SIGTERM', timeout: 5_000 },
			name: `fakes:${FAKES_PORT}`,
		},
		{
			command: `node node_modules/vite/bin/vite.js preview --host 127.0.0.1 --port ${ADMIN_PORT} --strictPort`,
			url: ADMIN_URL,
			reuseExistingServer: false,
			timeout: 60_000,
			env: { SELLRIGHT_API_ORIGIN: API_URL, SELLRIGHT_BUILD_SUFFIX: 'e2e' },
			name: 'admin',
		},
	],
});
