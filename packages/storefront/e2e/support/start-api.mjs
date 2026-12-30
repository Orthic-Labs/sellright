// Playwright webServer command for the engine under test: engine/scripts/e2e/start.mjs with this suite's settings. The
// engine's payment providers and message receivers are the mock (mock-gateways.mjs), its mail goes to the mock's SMTP sink,
// and its scheduler runs. Everything else (catalog, shipping, gateways, ...) is seeded over the admin API by global-setup.ts.
import { mkdirSync, readdirSync, readFileSync, rmSync } from 'node:fs';
import { join } from 'node:path';
import pg from 'pg';
import { startEngine } from '../../../../engine/scripts/e2e/start.mjs';
import {
  API_PORT, CATALOG_DIR, DB_ADMIN_URL, DB_APP_URL, DB_NAME, DB_OWNER_URL, MOCK_PORT, MOCK_URL, OWNER_EMAIL, OWNER_PASSWORD, RUN_DIR,
  SMTP_PORT, STORE_SLUG, STORE_URL, assertSafeTargets,
} from './env.mjs';

assertSafeTargets();

// Catalog manifest output (E2E_CATALOG_DIR): start every run from an empty directory. Only a directory that is
// empty, or that the publisher itself claimed for the e2e store (owner.json), is ever emptied.
if (CATALOG_DIR) {
  mkdirSync(CATALOG_DIR, { recursive: true });
  const entries = readdirSync(CATALOG_DIR);
  if (entries.length > 0) {
    let owner;
    try { owner = JSON.parse(readFileSync(join(CATALOG_DIR, 'owner.json'), 'utf8')); } catch { /* not a catalog dir */ }
    if (owner?.source !== 'sellright' || owner?.storeSlug !== STORE_SLUG) {
      console.error(`[e2e] refusing to reset E2E_CATALOG_DIR ${CATALOG_DIR}: not empty and not an e2e catalog directory`);
      process.exit(1);
    }
    for (const entry of entries) rmSync(join(CATALOG_DIR, entry), { recursive: true, force: true });
  }
}

await startEngine({
  Client: pg.Client, database: DB_NAME, adminUrl: DB_ADMIN_URL, ownerUrl: DB_OWNER_URL, appUrl: DB_APP_URL, cwd: RUN_DIR,
  env: {
    PORT: String(API_PORT),
    TURNSTILE_DISABLED: 'true',
    STOREFRONT_URL: STORE_URL,
    DOWNLOAD_URL_SECRET: 'abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789',
    SELLRIGHT_MASTER_KEY: '1122334455667788112233445566778811223344556677881122334455667788',
    ADMIN_EMAIL: OWNER_EMAIL,
    ADMIN_PASSWORD: OWNER_PASSWORD,
    BOOTSTRAP_STORE_SLUG: STORE_SLUG,
    BOOTSTRAP_STORE_NAME: 'E2E Store',
    BOOTSTRAP_STORE_CURRENCY: 'USD',
    // Bare host, no port: the storefront SSR (127.0.0.1:4398) and a direct API call (127.0.0.1:3398) both resolve to this store.
    BOOTSTRAP_STORE_HOSTNAMES: '127.0.0.1',
  },
  serve: {
    HARNESS_FAKE_PROVIDER: MOCK_URL,
    HARNESS_RECEIVERS: `127.0.0.1:${MOCK_PORT}`,
    // Real outbox + webhook + gateway-event workers, with the one-minute passes every second. Gateway auto-recovery stays off
    // (it would race specs that deliberately leave an attempt pending).
    JOBS_ENABLED: '1',
    JOBS_FAST_INTERVAL_MS: '1000',
    JOBS_GATEWAY_RECOVERY_APPLY: '0',
    SMTP_ENABLED: 'true',
    SMTP_HOST: '127.0.0.1',
    SMTP_PORT: String(SMTP_PORT),
    SMTP_FROM: 'shop@e2e.example.net',
    // Passwordless sign-in is OFF unless a deployment (or store.config.auth) opts in; the account specs exercise it.
    MAGIC_LINK_ENABLED: 'true',
    // e2e/sign-in-panel-layout.spec.ts: a Google button to hold a place for.
    ...(process.env.E2E_GOOGLE_CLIENT_ID ? { GOOGLE_CLIENT_ID: process.env.E2E_GOOGLE_CLIENT_ID } : {}),
    // The real catalog publisher needs all three; only when the run asked for a catalog directory.
    ...(CATALOG_DIR ? { CATALOG_DIR, STORE_SLUG, CATALOG_MANIFEST_JOBS_ENABLED: '1' } : {}),
  },
});
