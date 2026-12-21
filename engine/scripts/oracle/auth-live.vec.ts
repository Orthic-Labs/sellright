/**
 * Both engines on one disposable database (see internal/auth/crossengine_test.go). LIVE_STEP=issue writes sessions, a token
 * and a password hash made by TypeScript and then drains forty rate-limit keys together with the Go test; LIVE_STEP=check uses
 * what Go issued. Run issue in the background, the Go test beside it, then check.
 */
import { existsSync, readFileSync, writeFileSync } from 'node:fs';
import { expect, it } from 'vitest';
import pg from 'pg';

if (!/@127\.0\.0\.1:55432\/\w+_test$/.test(process.env.DATABASE_URL ?? '')) throw new Error('refusing a database outside the sandbox');
const F = process.env.ENGINE_AUTH_LIVE!;
process.env.NODE_ENV = 'test'; process.env.RATE_LIMIT_BACKEND = 'postgres';
const [store, customer, admin, agent] = [1, 2, 3, 4].map((n) => `0c0c0c0c-0000-4000-8000-00000000000${n}`) as [string, string, string, string];

it(process.env.LIVE_STEP!, async () => {
  const S = await import('../src/auth/session.js'), A = await import('../src/auth/admin-session.js'), T = await import('../src/auth/admin-api-token.js'), P = await import('../src/auth/password.js'), R = await import('../src/auth/rate-limit.js'), X = await import('../src/auth/totp-secret.js'), db = await import('../src/db/client.js');
  if (process.env.LIVE_STEP === 'issue') {
    const o = new pg.Client(process.env.OWNER_URL); await o.connect();
    await o.query(`INSERT INTO store (id, slug, name) VALUES ('${store}', 'live', 'Live')`); await o.query(`INSERT INTO customer (id, store_id, email) VALUES ('${customer}', '${store}', 'c@example.test')`);
    await o.query(`INSERT INTO admin_user (id, email, kind) VALUES ('${admin}', 'a@example.test', 'human'), ('${agent}', 'g@agents.invalid', 'agent')`); await o.query(`INSERT INTO admin_user_store (admin_user_id, store_id, role) VALUES ('${admin}', '${store}', 'owner'), ('${agent}', '${store}', 'staff')`); await o.end();
    const hammerAt = Date.now() + 25000;
    const f = { Store: store, Customer: customer, Admin: admin, Agent: agent, CustomerToken: await db.withStore(store, (tx) => S.createSession(tx, store, customer)), AdminToken: await A.createAdminSession(admin),
      AgentToken: (await db.withStore(store, (tx) => T.mintAgentToken(tx, { adminUserId: agent, storeId: store, name: 'ts', createdBy: null, expiresAt: null }))).token, PasswordHash: await P.hashPassword('synthetic password'), HammerAt: hammerAt };
    writeFileSync(F, JSON.stringify(f)); await new Promise((r) => setTimeout(r, hammerAt - Date.now()));
    let n = 0; for (let i = 0; i < 600; i++) if ((await R.attemptRetryAfter('2001:db8:1:2:ffff::1', `Cross-${i % 40}@Example.test`)) === 0) n++;
    writeFileSync(F + '.ts', String(n)); return;
  }
  expect(existsSync(F + '.go')).toBe(true);
  const f = JSON.parse(readFileSync(F + '.go', 'utf8')), ts = Number(readFileSync(F + '.ts', 'utf8'));
  expect((await db.withStore(store, (tx) => S.resolveCustomer(tx, f.GoCustomer)))?.id).toBe(customer);
  expect((await A.resolveAdmin(f.GoAdmin))?.id).toBe(admin); expect((await T.resolveAgentByToken(f.GoAgent))?.id).toBe(agent);
  expect(await P.verifyPassword('synthetic password', f.GoHash)).toBe(true); expect(await P.verifyPassword('wrong', f.GoHash)).toBe(false); expect(P.passwordNeedsRehash(f.GoHash)).toBe(false);
  expect(X.openTotpSecret(admin, f.GoTOTP)).toBe('JBSWY3DPEHPK3PXP');
  console.log(`admitted: TypeScript ${ts}, Go ${f.GoAdmitted}`); expect(ts + f.GoAdmitted).toBe(40 * 8); expect(Math.min(ts, f.GoAdmitted)).toBeGreaterThan(0);
}, 60000);
