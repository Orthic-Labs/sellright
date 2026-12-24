/** Starts the engine for a browser suite (packages/{admin,storefront}/e2e/support/start-api.mjs): a new database, migrated and
 *  bootstrapped, then the engine on it, until a signal ends it.
 *
 *  SELLRIGHT_ENGINE names the binary; the default is engine/bin/sellright-engine (`pnpm engine:build`). NODE_ENV=test is what
 *  contains it: with HARNESS_FAKE_PROVIDER and HARNESS_RECEIVERS every payment call and every message goes to those two
 *  loopback addresses and nothing leaves the machine. The engine refuses those settings anywhere else. */
import { spawn, spawnSync } from 'node:child_process';
import { existsSync, mkdirSync } from 'node:fs';
import { resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('../../../', import.meta.url));
const binary = resolve(process.env.SELLRIGHT_ENGINE ?? `${root}engine/bin/sellright-engine`);

/** @param {{ Client: any, database: string, adminUrl: string, ownerUrl: string, appUrl: string, cwd: string, env: Record<string,string>, serve: Record<string,string>, keep?: boolean }} o
 *  Client is pg's, from the calling package. env is for every step, serve is added for the engine itself.
 *  keep: start the engine again on the database an earlier call made, for a suite that stops it midway. */
export async function startEngine(o) {
  if (!/^[a-z0-9_]+_e2e$/.test(o.database)) throw new Error(`refusing to recreate database "${o.database}": the name must end in _e2e`);
  if (!existsSync(binary)) {
    console.error(`[e2e] ${binary} is missing: run \`pnpm engine:build\` first`);
    process.exit(1);
  }
  mkdirSync(o.cwd, { recursive: true });
  const sql = async (url, ...statements) => {
    const c = new o.Client({ connectionString: url });
    await c.connect();
    try { for (const s of statements) await c.query(s); } finally { await c.end(); }
  };
  if (!o.keep) await sql(o.adminUrl, `DROP DATABASE IF EXISTS "${o.database}" WITH (FORCE)`, `CREATE DATABASE "${o.database}"`);

  // Nothing from the caller's shell (gateway keys, other database addresses) reaches the engine.
  const base = { PATH: process.env.PATH ?? '', HOME: process.env.HOME ?? '', NODE_ENV: 'test', HOST: '127.0.0.1', RATE_LIMIT_BACKEND: 'memory', ...o.env };
  for (const step of ['migrate', 'bootstrap']) {
    const r = spawnSync(binary, [step], { cwd: o.cwd, env: { ...base, DATABASE_URL: o.ownerUrl }, stdio: 'inherit' });
    if (r.status !== 0) {
      console.error(`[e2e] ${step} failed (exit ${r.status})`);
      process.exit(r.status ?? 1);
    }
  }

  // The engine serves only as a role that row-level security holds.
  const app = new URL(o.appUrl), role = decodeURIComponent(app.username), password = decodeURIComponent(app.password).replace(/'/g, "''");
  if (o.appUrl === o.ownerUrl) throw new Error('the engine needs its own unprivileged role: set E2E_APP_DATABASE_URL');
  await sql(o.ownerUrl,
    `DO $$ BEGIN
      IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '${role}') THEN
        CREATE ROLE "${role}" LOGIN PASSWORD '${password}' NOSUPERUSER NOCREATEDB NOCREATEROLE NOINHERIT NOBYPASSRLS;
      END IF; END $$`,
    `GRANT CONNECT ON DATABASE "${o.database}" TO "${role}"`, `GRANT USAGE ON SCHEMA public TO "${role}"`,
    `GRANT SELECT, INSERT, UPDATE, DELETE ON ALL TABLES IN SCHEMA public TO "${role}"`, `GRANT USAGE, SELECT ON ALL SEQUENCES IN SCHEMA public TO "${role}"`);

  const child = spawn(binary, [o.serve.JOBS_ENABLED === '1' ? 'worker' : 'serve'], { cwd: o.cwd, env: { ...base, JOBS_ENABLED: '0', ...o.serve, DATABASE_URL: o.appUrl }, stdio: 'inherit' });
  for (const signal of ['SIGTERM', 'SIGINT']) process.on(signal, () => child.kill(signal));
  child.on('exit', (code, signal) => process.exit(signal ? 0 : (code ?? 0)));
}
