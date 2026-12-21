/**
 * Differential corpus for the Go admin and shop middleware chain. The real application is built, its real middleware is
 * kept, and every route handler is replaced by one that runs only requireAdmin and requireStore. Each admin route is then
 * called as every kind of principal over every credential transport. No database: the resolvers and the audit writer are
 * replaced by fixtures.
 */
import { writeFileSync } from 'node:fs';
import { it, vi } from 'vitest';
import { Hono } from 'hono';

const audits: unknown[] = [];
const store = (role: string, permissions: unknown = null) => ({ storeId: 's1', slug: 'alpha', name: 'Alpha', currency: 'USD', taxRate: 0, shippingTaxable: false, role, permissions, requireTotp: false });
const human = (role: string, over = {}) => ({ id: 'h-' + role, email: role + '@example.test', kind: 'human', auth: 'session', apiTokenId: null, isInstallationAdmin: false, stepUpAt: null, stepUpEpoch: null, securityEpoch: 0, stores: [store(role)], ...over });
const agent = (role: string, permissions: unknown = null) => ({ ...human(role), id: 'a-' + role, email: role + '@agents.invalid', kind: 'agent', apiTokenId: 't1', stores: [store(role, permissions)] });
const PRINCIPALS: Record<string, any> = {
  owner: human('owner'), manager: human('manager'), staff: human('staff'), read_only: human('read_only'), nostore: human('owner', { stores: [] }),
  enrol: human('manager', { totpRequired: true, totpEnabled: false, passkeyEnabled: false }), enrolled: human('manager', { totpRequired: true, totpEnabled: false, passkeyEnabled: true }),
  review: human('owner', { passkeyReviewRequired: true }), both: human('owner', { totpRequired: true, passkeyReviewRequired: true }),
  agent_staff: agent('staff', { refunds: true, cancel_orders: true, account_credit: true }), agent_manager: agent('manager'), agent_read: agent('read_only'), sra_agent: { ...agent('manager'), auth: 'api_token' },
};
const resolve = async (token: string) => { if (token.includes('boom')) throw new Error('lookup failed'); return PRINCIPALS[token] ?? null; };
vi.mock('../src/auth/admin-session.js', async (orig) => ({ ...await orig<object>(), resolveAdmin: (t: string) => resolve(t) }));
vi.mock('../src/auth/admin-api-token.js', async (orig) => ({ ...await orig<object>(), resolveAgentByToken: (t: string) => resolve(t) }));
vi.mock('../src/db/client.js', async (orig) => ({ ...await orig<object>(), withStore: async (_id: string, fn: (tx: unknown) => unknown) => fn({
  insert: () => ({ values: (v: any) => { audits.push([v.action, v.actor, v.entityId, v.data]); const p: any = Promise.resolve(); p.returning = async () => [{ id: 'row' }]; return p; } }),
  update: () => ({ set: (v: any) => ({ where: async () => { audits.push(['status', v.data]); } }) }) }) }));
vi.mock('../src/store-publish-gate.js', async (orig) => ({ ...await orig<object>(), storePublishGate: () => (_c: unknown, next: () => Promise<void>) => next() }));
process.env.NODE_ENV = 'test'; process.env.DATABASE_URL = 'postgres://x@127.0.0.1:1/x_test';

it('writes the corpus', async () => {
  const { buildHttpApp } = await import('../src/app.js');
  const { requireAdmin, requireStore, HttpError } = await import('../src/routes/admin-helpers.js');
  const real = buildHttpApp(); const app = new Hono(); const table: string[][] = [];
  const middleware = (r: { path: string; method: string }) => r.path.includes('*') || r.method === 'ALL';
  for (const r of real.routes) {
    // The upload admission on /v1/admin/assets repeats the CSRF check and then runs the upload handler's own guards; it is not part of the chain.
    if (middleware(r)) { if (r.method === 'ALL' && /^\/(\*|v1\/\*|v1\/admin\/\*|v1\/shop\/\*)$/.test(r.path)) app.use(r.path, r.handler as any); if (!r.path.includes('*')) table.push([r.method, r.path]); continue; }
    table.push([r.method, r.path]);
    app.on(r.method, r.path, async (c) => { if (!c.req.path.startsWith('/v1/admin')) return c.json({ ok: 1 }); const { admin } = await requireAdmin(c as any); return c.json({ ok: requireStore(admin, c as any).role }, c.req.method === 'POST' ? 201 : 200); });
  }
  app.onError((e, c) => e instanceof HttpError ? c.json({ error: { code: e.code, message: e.message } }, e.status) : c.json({ error: { code: 'INTERNAL_ERROR', message: 'internal error' } }, 500));
  app.notFound((c) => c.json({ error: { code: 'NOT_FOUND', message: 'not found' } }, 404));
  const results: string[] = [], index = new Map<string, number>(), rows: unknown[] = [];
  const TRANSPORT: Record<string, (t: string) => Record<string, string>> = {
    bearer: (t) => ({ authorization: 'Bearer ' + t }), cookie: (t) => ({ cookie: `sr_admin=${t}; sr_csrf=c1`, 'x-csrf-token': 'c1' }), nocsrf: (t) => ({ cookie: `sr_admin=${t}; sr_csrf=c1` }), badcsrf: (t) => ({ cookie: `sr_admin=${t}; sr_csrf=c1`, 'x-csrf-token': 'c2' }),
    mixed: (t) => ({ authorization: 'x', cookie: `sr_admin=${t}` }), none: () => ({}), basic: () => ({ authorization: 'Basic abc' }), purge: () => ({ 'x-cache-admin-token': 'k' }), shop: () => ({ cookie: 'sr_cust=s; sr_cust_csrf=c' }), shopok: () => ({ cookie: 'sr_cust=s; sr_cust_csrf=c', 'x-csrf-token': 'c' }), guest: () => ({ cookie: 'sr_cust_csrf=c' }), };
  async function call(method: string, path: string, who: string, via: string) {
    audits.length = 0; const res = await app.request('http://api.test' + path, { method, headers: TRANSPORT[via]!(who) });
    let body: any = null; try { body = method === 'HEAD' ? null : JSON.parse(await res.text()); } catch { /* no JSON */ }
    // Paths and routes in audits repeat the input; they are kept only as "same" or their own text.
    const out = JSON.stringify([res.status, body?.error?.code ?? '', body?.error?.message ?? '', body?.ok ?? null, audits.map((a: any) => a.map((x: any) => x && typeof x === 'object' ? { ...x, path: x.path === path ? '=' : x.path } : x))]);
    if (!index.has(out)) { index.set(out, results.length); results.push(out); }
    rows.push([method, path, who, via, index.get(out)]);
  }
  const own = [...new Set(table.filter(([m, p]) => m !== 'ALL' && p!.startsWith('/v1/admin')).map((r) => r.join(' ')))].map((k) => k.split(' ') as [string, string]);
  const concrete = (p: string) => p.replace(/:[A-Za-z0-9_]+/g, 'x1');
  const WHO = [...Object.keys(PRINCIPALS), 'dead', 'sra_dead', 'boom'];
  for (const [m, p] of own) for (const who of WHO) await call(m, concrete(p), who, 'bearer');
  for (const [m, p] of own) { for (const via of ['cookie', 'nocsrf', 'badcsrf', 'mixed']) for (const who of ['owner', 'agent_staff']) await call(m, concrete(p), who, via); for (const via of ['none', 'basic', 'purge']) await call(m, concrete(p), '', via); }
  const paths = [...new Set(own.map(([, p]) => concrete(p)))];
  for (const p of paths) for (const m of ['GET', 'HEAD', 'POST', 'PUT', 'PATCH', 'DELETE']) for (const who of ['agent_manager', 'enrol', 'dead']) await call(m, p, who, 'bearer');
  const ODD = ['/v1/admin', '/v1/admin/', '/v1/administer', '/v1/admin/login/', '/v1/admin/%6Cogin', '/v1/%61dmin/me', '/v1/admin/products/a%2Fb', '/v1/admin/products/a%20b', '/v1/admin/products/%E0%A4', '/v1/admin/products/%252e', '/v1/admin//me', '/v1/admin/cache/purge', '/v1/admin/cache/%70urge', '/v1/admin/x/../me', '/v1/admin/x/%2e%2e/me', '/v1/shop/../admin/me', '/v1/admin/./products/x1', '/v1/admin/nope', '/v1/admin/products/bulk-stock', '/v1/admin/staff/accept', '/v1/admin/staff/accep%74', '/V1/ADMIN/me', '/v1/admin/me?x=1'];
  for (const p of ODD) for (const m of ['GET', 'HEAD', 'POST', 'DELETE']) for (const [who, via] of [['owner', 'bearer'], ['owner', 'cookie'], ['owner', 'nocsrf'], ['agent_manager', 'bearer'], ['agent_manager', 'nocsrf'], ['dead', 'bearer'], ['boom', 'bearer'], ['enrol', 'bearer'], ['', 'none'], ['', 'purge']] as const) await call(m, p, who, via);
  const shop = [...new Set(table.filter(([m, p]) => m !== 'ALL' && p!.startsWith('/v1/shop')).map((r) => r.join(' ')))].map((k) => k.split(' ') as [string, string]);
  for (const [m, p] of [...shop, ['POST', '/v1/shop'], ['POST', '/v1/shop/auth/%6Cogin'], ['POST', '/v1/shopper']] as [string, string][]) for (const via of ['shop', 'shopok', 'guest', 'none', 'bearer']) await call(m, concrete(p), 'tok', via);
  writeFileSync(process.env.FUZZ_OUT! + '/guard.jsonl', [JSON.stringify({ kind: 'table', in: table, out: results.map((r) => JSON.parse(r)) }), ...rows.map((r) => JSON.stringify(r))].join('\n') + '\n');
}, 600000);
