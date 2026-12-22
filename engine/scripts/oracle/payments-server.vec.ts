/** The TypeScript engine as a process, for internal/payments/paytest: the real createApp on a loopback port, every
 *  provider host redirected to the test's fake, any other outside address refused, and a second port that runs the
 *  recovery jobs on request. It is started by the Go test, not by vitest:
 *    PAY_PORT, PAY_JOBS_PORT, PAY_FAKE, DATABASE_URL, ... node --import tsx payments-server.vec.ts
 *  The refund and webhook scenarios run against this server too. */
import http from 'node:http';
import https from 'node:https';
import { syncBuiltinESMExports } from 'node:module';

const fake = new URL(process.env.PAY_FAKE!);
const PROVIDERS = new Set(['sandbox.nmi.com', 'secure.nmi.com', 'api.stripe.com', 'sandbox.gateway.sezzle.com', 'gateway.sezzle.com']);
const LOCAL = new Set(['127.0.0.1', 'localhost', '::1', '[::1]']);
const realFetch = globalThis.fetch;
globalThis.fetch = (async (input: any, init: any) => {
  const url = new URL(typeof input === 'string' || input instanceof URL ? input : input.url);
  if (PROVIDERS.has(url.hostname)) return realFetch(`${fake.origin}/${url.hostname}${url.pathname}${url.search}`, init);
  if (!LOCAL.has(url.hostname)) throw new Error(`blocked outbound fetch to ${url.hostname}`);
  return realFetch(input, init);
}) as typeof fetch;
const plain = http.request;
for (const mod of [https, http] as any[]) {
  const real = mod.request;
  mod.request = (...args: any[]) => {
    const o = typeof args[0] === 'string' || args[0] instanceof URL ? new URL(args[0]) : args[0] ?? {};
    const host = String(o.hostname ?? o.host ?? '').replace(/:\d+$/, '');
    if (PROVIDERS.has(host)) {
      return plain({ method: o.method, headers: o.headers, hostname: fake.hostname, port: fake.port, path: `/${host}${o.path ?? o.pathname ?? '/'}`, agent: false } as any, ...args.slice(1).filter((a) => typeof a === 'function'));
    }
    if (host && !LOCAL.has(host)) throw new Error(`blocked outbound request to ${host}`);
    return real(...args);
  };
}
syncBuiltinESMExports();

const { createApp } = await import('../src/sdk/create-app.js');
const app = await createApp({ migrations: 'skip' });
const { registerPolicies } = await import('./settlement-lib.js');
registerPolicies();
await app.start({ handleSignals: false });

const { recoverGatewayAttempts, verifyReturnedSezzleAttempts } = await import('../src/jobs/gateway-recovery.js');
const { reconcileGatewayEvents } = await import('../src/jobs/reconcile-gateway-events.js');
const sweeps = await import('../src/payments/stripe-reconcile.js');
const { withStore } = await import('../src/db/client.js');
const { sql } = await import('drizzle-orm');
const jobs: Record<string, (store: string, now: Date) => Promise<unknown>> = {
  recover: async (_store, now) => recoverGatewayAttempts({ apply: true, ageMin: 0, sezzleSessionExpiryMin: 60, maxAttempts: 3, backoffBaseMin: 5, now }),
  'recover-dry': async (_store, now) => recoverGatewayAttempts({ apply: false, ageMin: 0, sezzleSessionExpiryMin: 60, maxAttempts: 3, backoffBaseMin: 5, now }),
  events: async () => reconcileGatewayEvents(),
  returns: async () => verifyReturnedSezzleAttempts({ maxAgeMin: 15 }),
  stale: async (store, now) => sweeps.sweepStaleStripeIntents(store, now, 50, () => {}, now),
  balance: async (store, now) => sweeps.sweepStaleBalanceIntents(store, 50, () => {}, now),
  orphans: async (store, now) => sweeps.sweepOrphanPreMints(store, 50, () => {}, now),
  discover: async (store, now) => {
    const config = await withStore(store, async (tx) => (await tx.execute(sql`SELECT config FROM store WHERE id = ${store}`)).rows[0]!.config);
    return sweeps.discoverStaleUntrackedIntents(store, config, now, 50, () => {}, now);
  },
  cancel: async (store) => {
    const ids = await withStore(store, async (tx) => (await tx.execute(sql`SELECT id FROM "order" WHERE store_id = ${store} ORDER BY code`)).rows.map((r) => r.id as string));
    for (const id of ids) await sweeps.cancelOrderStripeIntents(store, id, 'boss@example.com');
    return {};
  },
};
http.createServer(async (req, res) => {
  const u = new URL(req.url!, 'http://x');
  try {
    const out = await jobs[u.searchParams.get('job')!]!(u.searchParams.get('store')!, new Date(Number(u.searchParams.get('now'))));
    res.end(JSON.stringify(out));
  } catch (e) { res.statusCode = 500; res.end(String((e as Error).stack)); }
}).listen(Number(process.env.PAY_JOBS_PORT), '127.0.0.1', () => console.log('ready'));
