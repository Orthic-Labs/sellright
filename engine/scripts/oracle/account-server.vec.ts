/** The TypeScript engine as a process, for internal/account/accounttest: the real createApp on a loopback port, the identity, bot
 *  check and verification providers redirected to the test's fake, every other outside address refused, and a second port
 *  that runs the restock and verification sweeps. The Go test starts it, not vitest:
 *    PORT, ACCT_JOBS_PORT, ACCT_FAKE, DATABASE_URL, ... node --import tsx account-server.vec.ts */
import dns from 'node:dns/promises';
import http from 'node:http';
import https from 'node:https';
import { syncBuiltinESMExports } from 'node:module';

const fake = new URL(process.env.ACCT_FAKE!);
const PROVIDERS = new Set(['oauth2.googleapis.com', 'appleid.apple.com', 'challenges.cloudflare.com', 'services.sheerid.com', 'auth.sheerid.com']);
const LOCAL = new Set(['127.0.0.1', 'localhost']);
const realFetch = globalThis.fetch;
globalThis.fetch = (async (input: any, init: any) => {
  const url = new URL(typeof input === 'string' || input instanceof URL ? input : input.url);
  if (PROVIDERS.has(url.hostname)) return realFetch(`${fake.origin}/${url.hostname}${url.pathname}${url.search}`, init);
  if (!LOCAL.has(url.hostname)) throw new Error(`blocked outbound fetch to ${url.hostname}`);
  return realFetch(input, init);
}) as typeof fetch;
// The guarded client resolves and pins the address first: give the providers a public one, then redirect the request.
(dns as any).lookup = async (host: string) => {
  if (!PROVIDERS.has(host)) throw new Error(`blocked lookup of ${host}`);
  return [{ address: '93.184.216.34', family: 4 }];
};
const plain = http.request;
for (const mod of [https, http] as any[]) {
  mod.request = (...args: any[]) => {
    const url = typeof args[0] === 'string' || args[0] instanceof URL ? new URL(args[0]) : null;
    const o = url ? (typeof args[1] === 'object' ? args[1] : {}) : args[0];
    const host = url ? url.hostname : String(o.hostname ?? o.host ?? '');
    if (!PROVIDERS.has(host)) throw new Error(`blocked outbound request to ${host}`);
    return plain({ method: o.method, headers: { ...o.headers, host: fake.host }, hostname: fake.hostname, port: fake.port, path: `/${host}${url ? url.pathname + url.search : o.path}`, agent: false } as any,
      ...args.filter((a) => typeof a === 'function'));
  };
}
syncBuiltinESMExports();

const { createApp } = await import('../src/sdk/create-app.js');
const app = await createApp({ migrations: 'skip' });
await app.start({ handleSignals: false });
const { sweepRestockEvents, notifyRestock } = await import('../src/routes/restock.js');
const { sweepExpiredVerifications } = await import('../src/sheerid/service.js');
const { withStore } = await import('../src/db/client.js');
const jobs: Record<string, (q: URLSearchParams) => Promise<unknown>> = {
  '/restock': async () => sweepRestockEvents({ limit: 200 }),
  '/notify': async (q) => ({ notified: await notifyRestock(q.get('store')!, q.get('variant')!) }),
  '/verifications': async (q) => withStore(q.get('store')!, (tx) => sweepExpiredVerifications(tx, q.get('store')!)),
};
http.createServer(async (req, res) => {
  const u = new URL(req.url!, 'http://x');
  try { res.end(JSON.stringify(await (jobs[u.pathname] ?? (async () => 'ok'))(u.searchParams))); } catch (e) { res.statusCode = 500; res.end(String((e as Error).stack)); }
}).listen(Number(process.env.ACCT_JOBS_PORT), '127.0.0.1');
