/** Kills the Go engine with SIGKILL while shoppers check out, starts it again and checks that no half order is left; then
 *  stops it with SIGTERM while a checkout is waiting and checks that this checkout still gets its answer.
 *  Usage: DATABASE_URL=… OWNER_DATABASE_URL=… SELLRIGHT_MIGRATIONS_DIR=… crash.mjs <engine binary> <port> [rounds]
 *  The database is a sandbox clone seeded with journey.sql. Only the processes started here are signalled. */
import { spawn, execFileSync } from 'node:child_process';
import http from 'node:http';
import { setTimeout as sleep } from 'node:timers/promises';

const [, , binary, port, rounds = '12'] = process.argv;
const base = { host: '127.0.0.1', port }, owner = process.env.OWNER_DATABASE_URL;
const env = { PATH: process.env.PATH, NODE_ENV: 'test', HOST: '127.0.0.1', PORT: port, JOBS_ENABLED: '0', DATABASE_URL: process.env.DATABASE_URL, SELLRIGHT_MIGRATIONS_DIR: process.env.SELLRIGHT_MIGRATIONS_DIR, SHUTDOWN_TIMEOUT_MS: '10000', RATE_LIMIT_BACKEND: 'memory' };
const sql = (q) => execFileSync('psql', ['-At', '-v', 'ON_ERROR_STOP=1', '-d', owner, '-c', q], { encoding: 'utf8' }).trim();
const fail = (m) => { console.error(`FAIL ${m}`); process.exitCode = 1; };
let ip = 0;
function send(method, path, body, headers = {}) {
  const text = body && JSON.stringify(body), n = ip++;
  return new Promise((ok) => {
    const r = http.request({ ...base, method, path, agent: false, headers: { 'x-store-slug': 'phase0-shop', 'x-real-ip': `198.18.${(n >> 8) & 255}.${n & 255}`, ...(text ? { 'content-type': 'application/json', 'content-length': Buffer.byteLength(text) } : {}), ...headers } },
      (res) => { let b = ''; res.on('data', (d) => { b += d; }); res.on('end', () => ok({ status: res.statusCode, body: b })); res.on('error', () => ok({ status: 0 })); });
    r.on('error', () => ok({ status: 0 })); if (text) r.write(text); r.end();
  });
}
async function start() {
  const p = spawn(binary, ['serve'], { env, stdio: ['ignore', 'ignore', 'inherit'] }); p.exited = new Promise((ok) => p.on('exit', (code, signal) => ok({ code, signal })));
  for (let i = 0; i < 100; i++) { if ((await send('GET', '/v1/readyz')).status === 200) return p; await sleep(100); }
  p.kill('SIGKILL'); throw new Error('the engine did not become ready');
}
const to = { fullName: 'Synthetic Buyer', line1: '1 Test St', city: 'Austin', province: 'TX', postalCode: '78701', country: 'US' };
const item = { sku: 'E2E-INSTOCK-1', quantity: 1 };
const body = (c) => ({ items: [item], cartToken: c.token, expectedRevision: c.revision, email: 'crash@example.com', shippingAddress: to, shippingMethodCode: 'e2e-flat', couponCodes: ['SAVE10'] });
const place = (c) => send('POST', '/v1/shop/checkout', body(c), { 'idempotency-key': c.key });

sql(`UPDATE stock SET on_hand = 100000 WHERE variant_id = (SELECT id FROM product_variant WHERE sku = 'E2E-INSTOCK-1')`);
const drift = `SELECT s.allocated - coalesce((SELECT sum(l.quantity) FROM order_line l JOIN "order" o ON o.id = l.order_id WHERE l.variant_id = s.variant_id AND o.idempotency_key LIKE 'crash-%'), 0) FROM stock s JOIN product_variant v ON v.id = s.variant_id WHERE v.sku = 'E2E-INSTOCK-1'`;
const before = sql(drift);
let answered = 0, cut = 0, committedButCut = 0;
for (let round = 0; round < Number(rounds); round++) {
  let engine = await start();
  const carts = await Promise.all(Array.from({ length: 24 }, async (_, i) => { const r = await send('POST', '/v1/shop/cart', { items: [item] }); if (r.status !== 200) throw new Error(`cart: ${r.status} ${r.body}`); const j = JSON.parse(r.body); return { token: j.token, revision: j.revision, key: `crash-${round}-${i}` }; }));
  const first = carts.map(place);
  // Wait for a growing number of commits, then a little more, so that kills land between and inside transactions.
  for (let i = 0, want = round * 2; i < 1000 && Number(sql(`SELECT count(*) FROM "order" WHERE idempotency_key LIKE 'crash-${round}-%'`)) < want; i++) await sleep(2);
  await sleep(round % 4); engine.kill('SIGKILL'); await engine.exited;
  const got = await Promise.all(first), placed = Number(sql(`SELECT count(*) FROM "order" WHERE idempotency_key LIKE 'crash-${round}-%'`)), ok = got.filter((r) => r.status === 200).length;
  answered += ok; cut += got.length - ok; committedButCut += placed - ok;
  if (placed < ok) fail(`round ${round}: ${ok} checkouts were confirmed, ${placed} orders exist`);
  engine = await start();
  const again = await Promise.all(carts.map(place));
  for (const [i, r] of again.entries()) { if (r.status !== 200) fail(`round ${round}: the retry was answered ${r.status} ${r.body}`); else if (got[i].status === 200 && JSON.parse(got[i].body).code !== JSON.parse(r.body).code) fail(`round ${round}: the retry made a second order`); }
  engine.kill('SIGKILL'); await engine.exited;
}
const total = Number(rounds) * 24;
for (const [name, q, expected] of [
  ['orders', `SELECT count(*) FROM "order" WHERE idempotency_key LIKE 'crash-%'`, String(total)],
  ['orders without exactly one line', `SELECT count(*) FROM "order" o WHERE idempotency_key LIKE 'crash-%' AND (SELECT count(*) FROM order_line l WHERE l.order_id = o.id) <> 1`, '0'],
  ['orders whose total does not add up', `SELECT count(*) FROM "order" WHERE idempotency_key LIKE 'crash-%' AND grand_total <> subtotal - discount_total + shipping_total + tax_total`, '0'],
  ['orders without a cart that names them', `SELECT count(*) FROM "order" o WHERE idempotency_key LIKE 'crash-%' AND NOT EXISTS (SELECT 1 FROM cart c WHERE c.converted_order_id = o.id AND c.status = 'converted')`, '0'],
  ['converted carts without an order', `SELECT count(*) FROM cart c WHERE status = 'converted' AND NOT EXISTS (SELECT 1 FROM "order" o WHERE o.id = c.converted_order_id)`, '0'],
  ['stock held for no order', drift, before],
]) { const v = sql(q); if (v !== expected) fail(`${name}: ${v}, want ${expected}`); }
console.log(`${rounds} kills: ${answered} checkouts answered, ${cut} cut off, ${committedButCut} of those had committed; ${total} orders after the retries`);
if (!answered || !cut) fail('the kills did not land in the middle of the work');

// ── a planned stop
const engine = await start(), r = await send('POST', '/v1/shop/cart', { items: [item] }), c = { ...JSON.parse(r.body), key: 'stop-1' };
const holder = spawn('psql', ['-q', '-d', owner, '-c', `BEGIN; SELECT 1 FROM stock WHERE variant_id = (SELECT id FROM product_variant WHERE sku = 'E2E-INSTOCK-1') FOR UPDATE; SELECT pg_sleep(2); COMMIT`], { stdio: 'ignore' });
await sleep(500); const waiting = place(c); await sleep(500);
const t = Date.now(); engine.kill('SIGTERM'); await sleep(200);
const late = await send('GET', '/v1/health'), answer = await waiting, end = await engine.exited; await new Promise((ok) => (holder.exitCode === null ? holder.on('exit', ok) : ok()));
if (answer.status !== 200) fail(`the checkout in flight was answered ${answer.status}`);
if (Date.now() - t < 600) fail('the checkout did not wait, so nothing was in flight');
if (![0, 503].includes(late.status)) fail(`a request after the stop was answered ${late.status}`);
if (end.code !== 0) fail(`exit ${end.code} ${end.signal}`);
console.log(`stop: the waiting checkout got ${answer.status}, a new request ${late.status || 'was refused'}, exit ${end.code} after ${Date.now() - t} ms`);
