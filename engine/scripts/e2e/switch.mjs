/** Rehearses moving a running store from the TypeScript engine to Go and back, with shoppers and staff at work the whole time:
 *    1 switch to Go   2 Go is killed under load; back to TypeScript   3 switch to Go again   4 planned way back   5 and forward
 *  Each engine runs as the stores do: one process for requests, one for jobs. A proxy stands where nginx does. A planned move
 *  holds new requests, lets the old engine finish (SIGTERM), and only then lets the new one write: both never write at once.
 *  Usage: switch.mjs [seconds of traffic between two steps]
 *  Environment: DATABASE_URL (serving role), OWNER_DATABASE_URL, TS_DIR (a copy of packages/api with src/), GO_ENGINE,
 *  SELLRIGHT_MIGRATIONS_DIR, OUT_DIR. The database is a sandbox clone with journey.sql; only processes started here are signalled. */
import { execFileSync, spawn } from 'node:child_process';
import { createHmac } from 'node:crypto';
import { closeSync, openSync, readFileSync } from 'node:fs';
import http from 'node:http';
import { setTimeout as sleep } from 'node:timers/promises';

const seconds = Number(process.argv[2] ?? 8), OUT = process.env.OUT_DIR ?? '/tmp', owner = process.env.OWNER_DATABASE_URL, PROXY = 47320, STAFF = process.env.STAFF_PATH ?? '/v1/admin/orders';
const sql = (q) => execFileSync('psql', ['-qAt', '-v', 'ON_ERROR_STOP=1', '-d', owner, '-c', q], { encoding: 'utf8' }).trim();
const problems = [], fail = (m) => { problems.push(m); console.error('FAIL', m); };

// ── a shop system that takes the webhooks
const SECRET = 'whsec-switch', received = new Map();
const receiver = http.createServer((q, r) => {
  let b = ''; q.on('data', (d) => { b += d; });
  q.on('end', () => {
    const m = JSON.parse(b);
    if (createHmac('sha256', SECRET).update(b).digest('hex') !== q.headers['x-sr-signature']) fail(`webhook ${m.id}: bad signature`);
    received.set(m.id, (received.get(m.id) ?? 0) + 1); r.end('{}');
  });
});
await new Promise((ok) => receiver.listen(0, '127.0.0.1', ok));

// ── the engines
const shared = {
  PATH: process.env.PATH, HOME: process.env.HOME, HOST: '127.0.0.1', DATABASE_URL: process.env.DATABASE_URL, DATABASE_URL_NONOWNER: process.env.DATABASE_URL,
  STOREFRONT_URL: 'http://localhost:4300', SMTP_ENABLED: 'false', HARNESS_RECEIVERS: `127.0.0.1:${receiver.address().port}`, JOBS_FAST_INTERVAL_MS: '1000',
  RATE_LIMIT_BACKEND: 'postgres', PGPOOL_MAX: '6', SHUTDOWN_TIMEOUT_MS: '10000', METRICS_ACCESS: 'loopback', SELLRIGHT_MIGRATIONS_DIR: process.env.SELLRIGHT_MIGRATIONS_DIR,
};
const kinds = { ts: { api: 27321, jobs: 27322 }, go: { api: 27323, jobs: 27324 } }, children = new Set();
process.on('exit', () => { for (const p of children) p.kill('SIGKILL'); });
let restarts = 0;
/** An outgoing connection can hold the port for a moment, where the system hands out every port above 1023. A process
 *  manager starts the engine again then, and so does this. */
async function start(kind, role) {
  for (let i = 0; ; i++) {
    try { return await launch(kind, role); } catch (e) {
      if (i === 9 || !/EADDRINUSE|address already in use/.test(readFileSync(`${OUT}/switch-${kind}-${role}.log`, 'utf8').slice(-1500))) throw e;
      restarts++; await sleep(200);
    }
  }
}
async function launch(kind, role) {
  const port = kinds[kind][role], file = `${OUT}/switch-${kind}-${role}.log`, log = openSync(file, 'a');
  const preload = new URL('./worker-preload.mjs', import.meta.url).pathname;
  const [cmd, args] = kind === 'ts' ? [process.execPath, ['--import', 'tsx', '--import', preload, 'src/index.ts']] : [process.env.GO_ENGINE, [role === 'api' ? 'serve' : 'worker']];
  const env = { ...shared, NODE_ENV: kind === 'ts' ? 'development' : 'test', PORT: String(port), JOBS_ENABLED: role === 'jobs' ? '1' : '0' };
  const p = spawn(cmd, args, { cwd: process.env.TS_DIR, stdio: ['ignore', log, log], env }); closeSync(log); children.add(p);
  p.exited = new Promise((ok) => p.on('exit', (code, signal) => { p.over = true; children.delete(p); ok({ code, signal }); }));
  for (let i = 0; i < 600 && !p.over; i++) {
    try { if ((await fetch(`http://127.0.0.1:${port}/v1/readyz`)).ok) return p; } catch { /* not yet */ }
    await sleep(50);
  }
  throw new Error(`${kind} ${role} did not start: see ${file}`);
}

// ── the proxy: sends requests to the engine in charge, and can hold them
let target = kinds.ts.api, held = null, open = 0; const by = {};
const proxy = http.createServer(async (q, r) => {
  while (held) await held.gate;
  const port = target; open++; r.on('close', () => { open--; });
  const up = http.request({ host: '127.0.0.1', port, method: q.method, path: q.url, headers: q.headers, agent: false }, (a) => {
    by[port] = (by[port] ?? 0) + 1; r.writeHead(a.statusCode, a.headers); a.pipe(r); a.on('error', () => r.destroy());
  });
  up.on('error', () => { if (r.headersSent) r.destroy(); else { r.writeHead(502); r.end(); } });
  q.pipe(up);
});
await new Promise((ok) => proxy.listen(PROXY, '127.0.0.1', ok));

// ── shoppers and staff
let ip = 0; const slowest = { ms: 0 };
function send(method, path, body, headers = {}) {
  const text = body && JSON.stringify(body), n = ip++, t = Date.now();
  return new Promise((ok) => {
    const end = (x) => { slowest.ms = Math.max(slowest.ms, Date.now() - t); ok(x); };
    const all = { 'x-store-slug': 'phase0-shop', 'x-real-ip': `10.${(n >> 16) & 255}.${(n >> 8) & 255}.${n & 255}`, ...(text ? { 'content-type': 'application/json', 'content-length': Buffer.byteLength(text) } : {}), ...headers };
    const r = http.request({ host: '127.0.0.1', port: PROXY, method, path, agent: false, headers: all }, (res) => {
      let b = ''; res.on('data', (d) => { b += d; }); res.on('end', () => end({ status: res.statusCode, body: b })); res.on('error', () => end({ status: 0 }));
    });
    r.on('error', () => end({ status: 0 })); if (text) r.write(text); r.end();
  });
}
const to = { fullName: 'Synthetic Buyer', line1: '1 Test St', city: 'Austin', province: 'TX', postalCode: '78701', country: 'US' }, item = { sku: 'E2E-INSTOCK-1', quantity: 1 };
let running = true, crashed = false, serial = 0; const orders = new Map(), broken = {}, stats = { requests: 0, cut_by_crash: 0 };
/** Asks until it is answered. A connection cut by the crash is the browser's to repeat; at any other time it is a failure. */
async function ask(what, ...req) {
  for (let i = 0; i < 400; i++) {
    const r = await send(...req); stats.requests++; if (r.status === 200) return r;
    const gone = r.status === 0 || r.status === 502;
    if (gone && crashed) { stats.cut_by_crash++; await sleep(100); continue; }
    broken[`${what} ${r.status}`] = (broken[`${what} ${r.status}`] ?? 0) + 1; if (gone) { await sleep(100); continue; }
    fail(`${what}: ${r.status} ${r.body?.slice(0, 200)}`); return null;
  }
  fail(`${what}: never answered`); return null;
}
async function shopper() {
  while (running) {
    const n = serial++, key = `switch-${n}`, made = await ask('cart', 'POST', '/v1/shop/cart', { items: [item] }); if (!made) return;
    const c = JSON.parse(made.body); await sleep(Math.random() * 200); // a cart may be opened on one engine and paid on the other
    const body = { items: [item], cartToken: c.token, expectedRevision: c.revision, email: 'switch@example.com', shippingAddress: to, shippingMethodCode: 'e2e-flat', couponCodes: ['SAVE10'] };
    const buy = () => ask('checkout', 'POST', '/v1/shop/checkout', body, { 'idempotency-key': key }), r = await buy(); if (!r) return;
    const code = JSON.parse(r.body).code; orders.set(key, code);
    if (n % 4 === 0) { await sleep(Math.random() * 500); const again = await buy(); if (again && JSON.parse(again.body).code !== code) fail(`${key} became two orders`); }
  }
}
async function staff() { // one sign-in for the whole rehearsal
  while (running) { await ask('order list', 'GET', STAFF, undefined, { authorization: 'Bearer journey-admin' }); await ask('products', 'GET', '/v1/shop/catalog/products'); await sleep(100); }
}

sql(`UPDATE stock SET on_hand = 1000000 WHERE variant_id = (SELECT id FROM product_variant WHERE sku = 'E2E-INSTOCK-1')`);
sql(`INSERT INTO webhook_endpoint (store_id, url, topics, secret) SELECT id, 'http://hooks.example/in', '{"*"}', '${SECRET}' FROM store WHERE slug = 'phase0-shop'`);
const drift = `SELECT s.allocated - coalesce((SELECT sum(l.quantity) FROM order_line l JOIN "order" o ON o.id = l.order_id WHERE l.variant_id = s.variant_id AND o.idempotency_key LIKE 'switch-%'), 0)
  FROM stock s JOIN product_variant v ON v.id = s.variant_id WHERE v.sku = 'E2E-INSTOCK-1'`;
const before = sql(drift), steps = [];

let live = { kind: 'ts', api: await start('ts', 'api'), jobs: await start('ts', 'jobs') };
const people = [...Array.from({ length: 6 }, shopper), staff(), staff()];
const traffic = async (name) => {
  const n = orders.size; slowest.ms = 0; await sleep(seconds * 1000);
  steps.push({ step: name, engine: live.kind, orders: orders.size - n, slowest_ms: slowest.ms }); if (orders.size - n < 5) fail(`${name}: only ${orders.size - n} orders`);
};
const stop = async (p, what) => { p.kill('SIGTERM'); const e = await p.exited; if (e.code !== 0) fail(`${what} ended with ${e.code} ${e.signal}`); };
const sessions = `SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND usename = 'sellright_app'`;

/** A planned move. The new engine is up and has checked the database before anything is held. */
async function move(kind, name) {
  const next = { kind, api: await start(kind, 'api') }, t = Date.now();
  held = {}; held.gate = new Promise((ok) => { held.lift = ok; });
  while (open) await sleep(2);
  const mine = Number(sql(sessions));
  await Promise.all([stop(live.api, `${live.kind} api`), stop(live.jobs, `${live.kind} jobs`)]);
  const leases = sql('SELECT count(*) FROM scheduler_lease WHERE expires_at > now()'); if (leases !== '0') fail(`${name}: ${leases} leases left`);
  target = kinds[kind].api; const h = held; held = null; h.lift(); const ms = Date.now() - t;
  next.jobs = await start(kind, 'jobs'); live = next; steps.push({ step: name, requests_held_ms: ms, connections_before: mine });
}
await traffic('before');
await move('go', 'switch to Go'); await traffic('on Go');
{ // Go dies without warning; the operator goes back
  const t = Date.now(); crashed = true; live.api.kill('SIGKILL'); live.jobs.kill('SIGKILL'); await Promise.all([live.api.exited, live.jobs.exited]);
  const api = await start('ts', 'api'); target = kinds.ts.api; const ms = Date.now() - t;
  // A dead worker's lease and claims end by themselves after 60 s and 10 minutes. Here time is moved, not the rule.
  sql(`UPDATE scheduler_lease SET expires_at = now() - interval '1 second'`); sql(`UPDATE webhook_delivery SET claimed_at = now() - interval '11 minutes' WHERE status = 'processing'`);
  live = { kind: 'ts', api, jobs: await start('ts', 'jobs') }; steps.push({ step: 'Go killed, back to TypeScript', shop_down_ms: ms }); await sleep(1000); crashed = false;
}
await traffic('back on TypeScript');
await move('go', 'switch to Go again'); await traffic('on Go again');
await move('ts', 'planned way back'); await traffic('on TypeScript again');
await move('go', 'final switch'); await traffic('on Go for good');
running = false; await Promise.all(people);
for (let i = 0; i < 90 && sql(`SELECT count(*) FROM webhook_delivery WHERE status <> 'delivered'`) !== '0'; i++) { sql(`UPDATE webhook_delivery SET next_attempt_at = now() WHERE status = 'pending'`); await sleep(1000); }
await Promise.all([stop(live.api, 'go api'), stop(live.jobs, 'go jobs')]); proxy.close(); receiver.close();

const mine = `idempotency_key LIKE 'switch-%'`;
for (const [name, q, want] of [
  ['orders', `SELECT count(*) FROM "order" WHERE ${mine}`, String(orders.size)],
  ['orders without exactly one line', `SELECT count(*) FROM "order" o WHERE ${mine} AND (SELECT count(*) FROM order_line l WHERE l.order_id = o.id) <> 1`, '0'],
  ['orders whose total does not add up', `SELECT count(*) FROM "order" WHERE ${mine} AND grand_total <> subtotal - discount_total + shipping_total + tax_total`, '0'],
  ['orders without a cart that names them', `SELECT count(*) FROM "order" o WHERE ${mine} AND NOT EXISTS (SELECT 1 FROM cart c WHERE c.converted_order_id = o.id AND c.status = 'converted')`, '0'],
  ['order numbers used twice', `SELECT count(*) - count(DISTINCT code) FROM "order"`, '0'],
  ['orders without their webhook', `SELECT count(*) FROM "order" o WHERE ${mine} AND NOT EXISTS (SELECT 1 FROM webhook_delivery d WHERE d.payload::text LIKE '%' || o.code || '%')`, '0'],
  ['webhooks not delivered', `SELECT count(*) FROM webhook_delivery WHERE status <> 'delivered'`, '0'],
  ['stock held for no order', drift, before],
]) { const v = sql(q); if (v !== want) fail(`${name}: ${v}, want ${want}`); }
const codes = new Set(sql(`SELECT code FROM "order" WHERE ${mine}`).split('\n')); for (const [k, c] of orders) if (!codes.has(c)) fail(`${k}: order ${c} was confirmed and does not exist`);
const twice = [...received.values()].filter((n) => n > 1).length, sent = Number(sql('SELECT count(*) FROM webhook_delivery'));
if (received.size !== sent) fail(`${received.size} webhooks arrived of ${sent}`);
if (twice > 25) fail(`${twice} webhooks arrived twice; only those in the killed worker's hands may`);
if (Object.keys(broken).length) fail(`requests failed outside the crash: ${JSON.stringify(broken)}`);
console.log(JSON.stringify({ steps, orders: orders.size, restarts, ...stats, webhooks: { sent, twice }, answered: { ts: by[kinds.ts.api], go: by[kinds.go.api] }, problems }, null, 1));
process.exit(problems.length ? 1 : 0);
