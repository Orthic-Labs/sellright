// Launches the generic storefront (packages/storefront/server-demo/entry.express.js) for the isolated demo. Anything that looks like
// a database or external-service credential is removed from the environment first. This process has no database: it only talks
// /v1/* back to the demo engine (port 4310).
import { spawn } from 'node:child_process';
import { fileURLToPath } from 'node:url';
import { resolve } from 'node:path';

for (const key of Object.keys(process.env)) {
  if (/^(DATABASE_URL|STRIPE_|SMTP_|GMAIL_|EMAIL_PASS|APNS_|GATEWAY_ACCOUNTS|SOURCE_DATABASE_URL|VENDURE_)/.test(key)) delete process.env[key];
}

const storefrontRoot = fileURLToPath(new URL('../../packages/storefront/', import.meta.url));
const entry = resolve(storefrontRoot, 'server-demo/entry.express.js');

const child = spawn(process.execPath, [entry], {
  cwd: storefrontRoot,
  stdio: 'inherit',
  env: {
    PATH: process.env.PATH,
    HOME: process.env.HOME,
    NODE_ENV: 'production',
    PORT: process.env.PORT ?? '4311',
    HOST: process.env.HOST ?? '127.0.0.1',
  },
});
child.on('exit', (code) => process.exit(code ?? 1));
for (const signal of ['SIGINT', 'SIGTERM']) process.on(signal, () => child.kill(signal));
