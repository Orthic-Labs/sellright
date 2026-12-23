// Playwright webServer command for the engine under test: engine/scripts/e2e/start.mjs with this suite's settings.
// Rows (catalog, customers, staff, orders) are seeded over the admin API by e2e/support/seed.ts in global setup.
import { mkdirSync, rmSync } from 'node:fs';
import { join } from 'node:path';
import pg from 'pg';
import { startEngine } from '../../../../engine/scripts/e2e/start.mjs';
import {
  API_PORT, DB_ADMIN_URL, DB_APP_URL, DB_NAME, DB_OWNER_URL, OWNER_EMAIL, OWNER_PASSWORD, RUN_DIR, STORE_SLUG, ADMIN_URL, SMTP_PORT, assertSafeTargets,
} from './env.mjs';
import { startSmtpSink } from './smtp-sink.mjs';

assertSafeTargets();
const MAILBOX_FILE = join(RUN_DIR, 'mailbox.jsonl'); // read by support/mailbox.ts
mkdirSync(RUN_DIR, { recursive: true });
rmSync(MAILBOX_FILE, { force: true });
startSmtpSink(SMTP_PORT, MAILBOX_FILE);

await startEngine({
  Client: pg.Client, database: DB_NAME, adminUrl: DB_ADMIN_URL, ownerUrl: DB_OWNER_URL, appUrl: DB_APP_URL, cwd: RUN_DIR,
  env: {
    PORT: String(API_PORT),
    STOREFRONT_URL: ADMIN_URL,
    // The admin SPA is served at the root of ADMIN_URL here: e-mailed invite links must point at it.
    ADMIN_PUBLIC_URL: ADMIN_URL,
    DOWNLOAD_URL_SECRET: 'abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789',
    SELLRIGHT_MASTER_KEY: '1122334455667788112233445566778811223344556677881122334455667788',
    ADMIN_EMAIL: OWNER_EMAIL,
    ADMIN_PASSWORD: OWNER_PASSWORD,
    BOOTSTRAP_STORE_SLUG: STORE_SLUG,
    BOOTSTRAP_STORE_NAME: 'E2E Store',
    BOOTSTRAP_STORE_CURRENCY: 'USD',
    // Bare host, no port: both the admin proxy (127.0.0.1:4399) and a direct API call (127.0.0.1:3399) resolve to this store.
    BOOTSTRAP_STORE_HOSTNAMES: '127.0.0.1',
    // Staff invites are e-mail-only: mail goes to the local sink (support/smtp-sink.mjs), never off-box.
    SMTP_ENABLED: 'true',
    SMTP_HOST: '127.0.0.1',
    SMTP_PORT: String(SMTP_PORT),
    SMTP_FROM: 'noreply@e2e.example.net',
    // Every request of the suite comes from one loopback address: the per-IP admin sign-in budget (default 50 / 15 min)
    // would otherwise throttle the suite itself. Per-account budgets keep their defaults; the engine's tests cover the IP one.
    ADMIN_AUTH_IP_MAX_FAILURES: '5000',
  },
  serve: {},
});
