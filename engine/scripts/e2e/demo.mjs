/** Runs the same visitors through the TypeScript demo wrapper (deploy/demo/interactive-server.mjs) and `sellright-engine
 *  demo`, one after the other, each on its own freshly cloned `sellright_demo`, and compares every answer (status,
 *  headers, body) and the rows left behind, with ids and times named or blanked. Sandbox only.
 *
 *  /home/vendure/go-phase0/run bash -c 'TS_ROOT=... GO_ENGINE=... OUT_DIR=... node engine/scripts/e2e/demo.mjs'
 *
 *  TS_ROOT holds deploy/demo/*.mjs, the built packages/api (dist, drizzle) and small stand-ins for the two demo builds
 *  (packages/admin/dist-demo/index.html, packages/storefront/dist-demo/q-manifest.json with the hash abc123). Both
 *  engines read the same tree. The database must be called sellright_demo for either to start, so no check is loosened. */
import { execFileSync, spawn } from 'node:child_process';
import { createHash, randomBytes } from 'node:crypto';
import { closeSync, mkdirSync, openSync, readFileSync, rmSync, writeFileSync } from 'node:fs';
import http from 'node:http';
import { setTimeout as sleep } from 'node:timers/promises';

const { TS_ROOT, GO_ENGINE, OUT_DIR, PGHOST, PGPORT } = process.env;
if (PGPORT !== '55432' || !PGHOST?.startsWith('/home/vendure/go-phase0/')) throw Error('run inside the sandbox');
if (!TS_ROOT || !GO_ENGINE || !OUT_DIR) throw Error('TS_ROOT, GO_ENGINE and OUT_DIR are required');
const PORT = 47410, STOREFRONT = 47411, DB = 'sellright_demo', SEEDED = 'demo_seed_test';
const sql = (db, q, user = 'phase0') => execFileSync('psql', ['-qAt', '-v', 'ON_ERROR_STOP=1', '-U', user, '-d', db, '-c', q], { encoding: 'utf8', timeout: 60000, maxBuffer: 1 << 26 }).trim();
const url = (user, db = DB) => `postgresql://${user}@localhost:55432/${db}?host=${encodeURIComponent(PGHOST)}`;
if (sql('postgres', `SELECT 1 FROM pg_database WHERE datname='${DB}'`)) throw Error(`${DB} already exists in the sandbox; somebody else may be using it`);

// ── the seeded baseline, made once with the real migrate and seed scripts
function node(script, args, env) {
  execFileSync(process.execPath, [`${TS_ROOT}/packages/api/dist/scripts/${script}`, ...args], { cwd: OUT_DIR, timeout: 300000, stdio: 'ignore', env: { PATH: process.env.PATH, HOME: process.env.HOME, ...env } });
}
function grants(db) {
  sql('postgres', `GRANT CONNECT ON DATABASE ${db} TO sellright_app`);
  for (const s of ["statement_timeout='30s'", "lock_timeout='5s'", "idle_in_transaction_session_timeout='15s'"]) sql('postgres', `ALTER ROLE sellright_app IN DATABASE ${db} SET ${s}`);
}
const drop = (db) => sql('postgres', `DROP DATABASE IF EXISTS ${db} WITH (FORCE)`);
let made = false;
function baseline() {
  execFileSync('/home/vendure/go-phase0/bin/mkdb.sh', [SEEDED], { timeout: 60000, stdio: 'ignore' });
  node('migrate.js', [], { NODE_ENV: 'test', DATABASE_URL: url('sellright', SEEDED) });
  sql('postgres', `ALTER DATABASE ${SEEDED} RENAME TO ${DB}`); made = true;
  node('seed-demo.js', ['--apply'], { NODE_ENV: 'test', DATABASE_URL: url('sellright'), SELLRIGHT_DEMO_SEED: '1', DEMO_ADMIN_PASSWORD: randomBytes(24).toString('hex') });
  sql('postgres', `ALTER DATABASE ${DB} RENAME TO ${SEEDED}`); made = false;
}

// ── a storefront that says what reached it
const storefront = http.createServer((q, r) => {
  const b = [];
  q.on('data', (d) => b.push(d));
  q.on('end', () => {
    const h = q.headers;
    r.writeHead(q.url.startsWith('/teapot') ? 418 : 200, { 'content-type': 'application/json', 'x-storefront': '1', ...(q.url.startsWith('/own-headers') ? { 'cache-control': 'public, max-age=5', 'set-cookie': ['a=1', 'b=2'] } : {}) });
    r.end(q.method === 'HEAD' ? undefined : JSON.stringify({ method: q.method, url: q.url, host: h.host, cookie: h.cookie ?? null, ua: h['user-agent'] ?? null, ae: h['accept-encoding'] ?? null, extra: h['x-extra'] ?? null, type: h['content-type'] ?? null, length: h['content-length'] ?? null, body: Buffer.concat(b).toString() }));
  });
});
const listen = () => new Promise((ok, no) => { storefront.once('error', no); storefront.listen(STOREFRONT, '127.0.0.1', ok); });

// ── one engine
const children = new Set();
process.on('exit', () => { for (const p of children) p.kill('SIGKILL'); });
const environment = (arm) => ({
    PATH: process.env.PATH, HOME: process.env.HOME, NODE_ENV: 'production', DATABASE_URL: url('sellright_app'), SELLRIGHT_DEMO: '1', DEMO_PORT: String(PORT), DEMO_BIND_HOST: '127.0.0.1', SELLRIGHT_STOREFRONT_PORT: String(STOREFRONT),
    DEMO_ADMIN_PASSWORD: randomBytes(32).toString('hex'), DOWNLOAD_URL_SECRET: randomBytes(32).toString('hex'), SMTP_ENABLED: 'false', TURNSTILE_DISABLED: 'true', JOBS_ENABLED: '0', JOBS_PUSH_ENABLED: '0',
    GATEWAY_ACCOUNTS_JSON: '[]', STOREFRONT_URL: 'https://demo.sellright.cc/shop', PGAPPNAME: 'sellright-demo', PGPOOL_MAX: '4', ASSET_DIR: `${OUT_DIR}/${arm}/assets`, DOWNLOAD_DIR: `${OUT_DIR}/${arm}/downloads`,
    ...(arm === 'go' ? { DEMO_ROOT: TS_ROOT } : {}),
});
const command = (arm) => (arm === 'ts' ? [process.execPath, [`${TS_ROOT}/deploy/demo/interactive-server.mjs`]] : [GO_ENGINE, ['demo']]);

// ── starts that must not happen: each must exit by itself, naming its reason, without ever listening
async function refusals(arm) {
  const cases = [
    ['another database', { DATABASE_URL: url('sellright_app', SEEDED) }, /Isolated demo configuration required/],
    ['jobs on', { JOBS_ENABLED: '1' }, /Isolated demo configuration required/],
    ['mail on', { SMTP_ENABLED: 'true' }, /Isolated demo configuration required/],
    ['a gateway key', { STRIPE_SECRET_KEY: 'sk_test_synthetic' }, /External service configuration forbidden: STRIPE_SECRET_KEY/],
    ['gateway accounts', { GATEWAY_ACCOUNTS_JSON: '[{}]' }, /Gateway accounts forbidden/],
    ['a public bind', { DEMO_BIND_HOST: '0.0.0.0' }, /loopback or the designated private nginx bridge/],
    ['a privileged role', { DATABASE_URL: url('phase0') }, /privileged|BYPASSRLS|superuser/i],
    ['a pending migration', {}, /Apply migrations first/, `DELETE FROM drizzle.__drizzle_migrations WHERE created_at=(SELECT max(created_at) FROM drizzle.__drizzle_migrations)`],
  ];
  for (const [name, more, reason, damage] of cases) {
    drop(DB);
    sql('postgres', `CREATE DATABASE ${DB} TEMPLATE ${SEEDED} OWNER sellright`); made = true;
    grants(DB);
    if (damage) sql(DB, damage);
    const file = `${OUT_DIR}/refusal-${arm}.log`, log = openSync(file, 'w');
    const [cmd, args] = command(arm);
    const p = spawn(cmd, args, { cwd: OUT_DIR, env: { ...environment(arm), ...more }, stdio: ['ignore', log, log] }); closeSync(log); children.add(p);
    const code = await Promise.race([new Promise((ok) => p.on('exit', (c) => ok(c))), sleep(20000).then(() => 'running')]);
    if (code === 'running') p.kill('SIGKILL');
    children.delete(p);
    const said = readFileSync(file, 'utf8');
    if (code === 'running' || code === 0 || !reason.test(said)) throw Error(`${arm} started or did not say why with ${name} (exit ${code}): ${said.slice(-400)}`);
    console.log(`${arm} refused: ${name}`);
  }
}
async function start(arm) {
  drop(DB);
  sql('postgres', `CREATE DATABASE ${DB} TEMPLATE ${SEEDED} OWNER sellright`); made = true;
  grants(DB);
  const file = `${OUT_DIR}/demo-${arm}.log`, log = openSync(file, 'w');
  const env = environment(arm);
  const [cmd, args] = command(arm);
  const p = spawn(cmd, args, { cwd: OUT_DIR, env, stdio: ['ignore', log, log] }); closeSync(log); children.add(p);
  p.exited = new Promise((ok) => p.on('exit', () => { p.over = true; children.delete(p); ok(); }));
  for (let i = 0; i < 600 && !p.over; i++) {
    try { if ((await fetch(`http://127.0.0.1:${PORT}/v1/readyz`)).ok) return p; } catch { /* not yet */ }
    await sleep(100);
  }
  p.kill('SIGKILL');
  throw new Error(`${arm} did not start: see ${file}`);
}
async function stop(p) {
  p.kill('SIGTERM');
  if (await Promise.race([p.exited.then(() => false), sleep(15000).then(() => true)])) { p.kill('SIGKILL'); throw Error('the server ignored SIGTERM'); }
}

// ── the client
const HEADERS = ['content-type', 'cache-control', 'location', 'set-cookie', 'x-robots-tag', 'x-content-type-options', 'referrer-policy', 'content-security-policy', 'content-disposition', 'x-export-rows', 'x-export-capped', 'x-storefront', 'vary', 'access-control-allow-origin', 'retry-after', 'allow'];
const browser = 'Mozilla/5.0 (demo e2e)';
const actor = (host = 'demo.sellright.cc') => ({ host, cookies: {}, origin: `https://${host}`, csrf: true });
function send(a, method, path, o = {}) {
  const body = o.body === undefined ? undefined : typeof o.body === 'string' ? o.body : JSON.stringify(o.body);
  const headers = { host: a.host, 'user-agent': browser, ...(method === 'GET' || method === 'HEAD' ? {} : { origin: a.origin, ...(a.csrf && a.cookies.sr_csrf ? { 'x-csrf-token': a.cookies.sr_csrf } : {}) }), ...(body === undefined ? {} : { 'content-type': 'application/json', 'content-length': Buffer.byteLength(body) }),
    ...(Object.keys(a.cookies).length ? { cookie: Object.entries(a.cookies).map(([k, v]) => `${k}=${v}`).join('; ') } : {}), ...o.headers };
  for (const k of Object.keys(headers)) if (headers[k] === null) delete headers[k];
  return new Promise((ok, no) => {
    const req = http.request({ host: '127.0.0.1', port: PORT, method, path, headers, timeout: 20000 }, (res) => {
      const b = [];
      res.on('data', (d) => b.push(d));
      res.on('end', () => {
        for (const set of res.headers['set-cookie'] ?? []) { const [k, v] = set.split(';')[0].split(/=(.*)/s); if (v) a.cookies[k] = v; else delete a.cookies[k]; }
        const raw = Buffer.concat(b);
        const declared = res.headers['content-length'];
        ok({ status: res.statusCode, headers: Object.fromEntries(HEADERS.map((h) => [h, res.headers[h] ?? null])), raw, badLength: method !== 'HEAD' && declared !== undefined && Number(declared) !== raw.length });
      });
      res.on('error', no);
    });
    req.on('timeout', () => req.destroy(Error(`${method} ${path}: no answer`)));
    req.on('error', no);
    req.end(body);
  });
}

// ── normalisation: what an engine makes up is named by the order it first showed it
function namer() {
  const names = new Map(), started = Date.now();
  const name = (kind) => (m) => { if (!names.has(m)) names.set(m, `<${kind}${names.size}>`); return names.get(m); };
  return (text) => text
    .replace(/\d{4}-\d\d-\d\d[T ]\d\d:\d\d(:\d\d(\.\d+)?)?(Z|\+00(:00)?)?/g, (m) => (Math.abs(Date.parse(m.replace(' ', 'T').replace(/\+00$/, 'Z')) - started) < 40 * 864e5 ? '<time>' : m))
    .replace(/demo-v-[0-9a-f]{32}/g, name('slug'))
    .replace(/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\b[0-9a-f]{64}\b|\b[0-9a-f]{48}\b|\b[0-9a-f]{32}\b|(?<![\w-])[\w-]{43}(?![\w-])/g, name('v'))
    .replace(/SR-[0-9A-Z]{4,}(-[0-9A-Z]+)*/g, name('code'));
}

// ── the rows left behind, of every table, with random values blanked
function rows(label) {
  const tables = sql(DB, `SELECT table_name FROM information_schema.tables WHERE table_schema='public' AND table_type='BASE TABLE' ORDER BY 1`).split('\n');
  const out = {};
  for (const t of tables) {
    // Counters of the rate limiter and the leases depend on the clock.
    if (/rate_limit|lease|^job/.test(t)) continue;
    const text = sql(DB, `SELECT coalesce(json_agg(to_jsonb(x)),'[]') FROM "${t}" x`);
    const blank = (v) => JSON.stringify(v)
      .replace(/\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(\.\d+)?(Z|[+-]\d\d(:\d\d)?)?/g, '<time>')
      .replace(/demo-v-[0-9a-f]{32}/g, '<slug>')
      .replace(/[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\b[0-9a-f]{64}\b|\b[0-9a-f]{48}\b|\b[0-9a-f]{32}\b|(?<![\w-])[\w-]{43}(?![\w-])/g, '<v>')
      .replace(/SR-[0-9A-Z]{4,}(-[0-9A-Z]+)*/g, '<code>')
      .replace(/\$argon2[^"]*/g, '<hash>');
    out[t] = JSON.parse(text).map(blank).sort();
  }
  writeFileSync(`${OUT_DIR}/rows-${label}.json`, JSON.stringify(out, null, 1));
  return out;
}

// ── the journey
async function journey(arm) {
  const answers = [], snapshots = {}, plain = namer();
  const step = async (name, a, method, path, o = {}) => {
    const r = await send(a, method, path, o);
    let body = r.raw.toString('utf8');
    // Both engines order these by a time or a count and then by a random id; ties are put in one order before comparing.
    if (o.sortBy && r.status === 200) { const j = JSON.parse(body); j.items.sort((x, y) => String(x[o.sortBy]).localeCompare(String(y[o.sortBy]))); body = JSON.stringify(j); }
    if (o.opaque) body = `<${r.raw.length > 100 ? 'file' : body}>`;
    else if (/^image|octet/.test(r.headers['content-type'] ?? '')) body = createHash('sha256').update(r.raw).digest('hex');
    answers.push({ name: name.replace(/[0-9a-f-]{36}/g, '<id>'), request: `${method} ${path.replace(/[0-9a-f-]{36}/g, '<id>').replace(/SR-[\w-]+/g, '<code>').replace(/rt=[\w.-]+/g, 'rt=<t>')}`, status: r.status, headers: plain(JSON.stringify(r.headers)), body: plain(body), badLength: r.badLength });
    let json; try { json = JSON.parse(r.raw.toString()); } catch { /* not JSON */ }
    if (o.want !== undefined && r.status !== o.want) throw Error(`${arm} ${name}: ${r.status}, the journey needs ${o.want}: ${r.raw.toString().slice(0, 300)}`);
    return json;
  };
  const anon = () => actor();

  // front door
  await step('robots', anon(), 'GET', '/robots.txt', { want: 200 });
  await step('readyz at start', anon(), 'GET', '/v1/readyz', { want: 200 });
  await step('health without a session', anon(), 'GET', '/v1/health', { want: 401 });
  await step('config without a session', anon(), 'GET', '/v1/shop/config', { want: 401 });
  await step('no session', anon(), 'GET', '/demo/session', { want: 401 });
  await step('probe HEAD', anon(), 'HEAD', '/shop', { want: 200 });
  for (const [n, ua] of [['curl', 'curl/8.5'], ['bot', 'Googlebot/2.1'], ['no agent', null]]) await step(`probe ${n}`, anon(), 'GET', '/shop', { headers: { 'user-agent': ua }, want: 200 });
  await step('unknown host', actor('evil.example'), 'GET', '/shop', { want: 403 });
  await step('apex host', actor('sellright.cc'), 'GET', '/v1/readyz', { want: 403 });
  await step('absolute target of another host', anon(), 'GET', 'http://evil.example/shop', { want: 403 });
  await step('enter', anon(), 'GET', '/enter', { want: 303 });
  await step('toolbar', anon(), 'GET', '/demo-admin.js', { want: 200 });
  await step('admin shell', anon(), 'GET', '/admin', { want: 200 });
  await step('admin deep link', anon(), 'GET', '/admin/orders', { want: 200 });
  await step('admin asset', anon(), 'GET', '/admin/assets/app.js', { want: 200 });
  await step('admin asset missing', anon(), 'GET', '/admin/assets/none.js', { want: 404 });
  await step('admin traversal', anon(), 'GET', '/admin/%2e%2e/%2e%2e/etc', { headers: { 'user-agent': null }, want: 200 });
  await step('asset', anon(), 'GET', '/assets/demo-seed/desk-tray.webp', { want: 200 });
  await step('asset head', anon(), 'HEAD', '/assets/demo-seed/desk-tray.webp', { want: 200 });
  await step('asset missing', anon(), 'GET', '/assets/none.png', { want: 404 });
  await step('asset root', anon(), 'GET', '/assets/', { want: 400 });
  await step('asset absolute', anon(), 'GET', '/assets//etc/hostname', { want: 400 });
  await step('asset encoded dots', anon(), 'GET', '/assets/..%2f..%2fetc%2fhostname', { want: 404 });
  await step('put a page', anon(), 'PUT', '/shop', { want: 403 });
  await step('session without origin', anon(), 'POST', '/demo/session', { headers: { origin: null }, want: 403 });
  await step('session hostile origin', anon(), 'POST', '/demo/session', { headers: { origin: 'https://evil.example' }, want: 403 });
  await step('session cross-site', anon(), 'POST', '/demo/session', { headers: { 'sec-fetch-site': 'cross-site' }, want: 403 });

  // a new visitor
  const a = actor();
  await step('first page', a, 'GET', '/shop?utm=1', { headers: { 'x-extra': 'kept', 'accept-encoding': 'br' }, want: 200 });
  await step('readyz with one', anon(), 'GET', '/v1/readyz', { want: 200 });
  const who = await step('session', a, 'GET', '/demo/session', { want: 200 });
  await step('session again', a, 'POST', '/demo/session', { body: {}, want: 200 });
  a.cookies.sr_cart = '00000000-0000-4000-8000-000000000000'; a.cookies.countryCode = 'US';
  await step('returning page', a, 'GET', '/checkout', { want: 200 });
  delete a.cookies.sr_cart; delete a.cookies.countryCode;
  await step('storefront status and headers', a, 'GET', '/own-headers', { want: 200 });
  await step('storefront other status', a, 'GET', '/teapot', { want: 418 });
  await step('storefront asset without a cookie', anon(), 'GET', '/build/q.js', { want: 200 });
  await step('postcode function', a, 'POST', '/checkout?qfunc=abc123', { body: '{"_entry":"1"}', headers: { 'content-type': 'application/qwik-json', 'x-qrl': 'abc123', 'x-csrf-token': null }, want: 200 });
  await step('other function', a, 'POST', '/checkout?qfunc=zzz', { body: '{}', headers: { 'content-type': 'application/qwik-json', 'x-qrl': 'zzz', 'x-csrf-token': null }, want: 403 });
  await step('function without session', anon(), 'POST', '/checkout?qfunc=abc123', { body: '{}', headers: { 'content-type': 'application/qwik-json', 'x-qrl': 'abc123' }, want: 403 });
  await step('function too large', a, 'POST', '/checkout?qfunc=abc123', { body: 'x'.repeat(2100), headers: { 'content-type': 'application/qwik-json', 'x-qrl': 'abc123' }, want: 413 });

  // the shop
  for (const p of ['/v1/shop/config', '/v1/shop/currencies', '/v1/shop/catalog/products', '/v1/shop/catalog/products?limit=2&page=2', '/v1/shop/catalog/products/studio-notebook', '/v1/shop/catalog/products/studio-notebook/stock', '/v1/shop/catalog/products/studio-notebook/reviews',
    '/v1/shop/catalog/search?term=desk', '/v1/shop/catalog/collections', '/v1/shop/collections/desk', '/v1/shop/shipping-methods', '/v1/shop/blog', '/v1/shop/catalog/products/none']) await step(p, a, 'GET', p);
  await step('forged tenant header', a, 'GET', '/v1/shop/catalog/products', { headers: { 'x-store-slug': 'demo' }, want: 200 });
  await step('head of a read', a, 'HEAD', '/v1/shop/catalog/products', { want: 200 });

  // cart, checkout, settlement
  const cart = await step('new cart', a, 'POST', '/v1/shop/cart', { body: { items: [{ sku: 'DEMO-TOTE', quantity: 2 }] }, want: 200 });
  const lines = `/v1/shop/cart/${cart.token}/lines`;
  const read = await step('read cart', a, 'GET', `/v1/shop/cart/${cart.token}`, { want: 200 });
  const added = await step('add a line', a, 'PATCH', lines, { body: { lines: [{ sku: 'DEMO-CUP', quantity: 1 }], expectedRevision: read.revision }, want: 200 });
  await step('stale change', a, 'PATCH', lines, { body: { lines: [{ sku: 'DEMO-CUP', quantity: 2 }], expectedRevision: 0 } });
  const coupon = await step('coupon', a, 'PATCH', lines, { body: { lines: [], couponCodes: ['WELCOME10'], expectedRevision: added.revision }, want: 200 });
  await step('estimate', a, 'POST', '/v1/shop/cart/estimate', { body: { cartToken: cart.token, shippingMethodCode: 'express', couponCode: 'WELCOME10' }, want: 200 });
  await step('estimate, no such cart', a, 'POST', '/v1/shop/cart/estimate', { body: { cartToken: '00000000-0000-4000-8000-000000000000', shippingMethodCode: 'standard' } });
  await step('quote', a, 'POST', '/v1/shop/shipping-methods', { body: { country: 'US', items: [{ sku: 'DEMO-TOTE', quantity: 2 }], couponCodes: ['WELCOME10'] }, want: 200 });
  for (const [n, body, path] of [['email on a cart', { items: [], email: 'a@b.co' }], ['real sku', { items: [{ sku: 'ABC', quantity: 1 }] }], ['too many units', { items: [{ sku: 'DEMO-TOTE', quantity: 11 }] }], ['extra key', { items: [{ sku: 'DEMO-TOTE', quantity: 1, price: 1 }] }], ['a number', '5'], ['not JSON', '{'], ['html', { couponCode: '<x>' }]])
    await step(`refused cart: ${n}`, a, 'POST', path ?? '/v1/shop/cart', { body, want: 400 });
  await step('too large', a, 'POST', '/v1/shop/cart', { body: { a: 'x'.repeat(12100) }, want: 413 });
  await step('gift card on checkout with html', a, 'POST', '/v1/shop/checkout', { body: { cartToken: cart.token, expectedRevision: coupon.revision, shippingMethodCode: 'standard', giftCardCode: '<x>' }, want: 400 });
  const order = { cartToken: cart.token, expectedRevision: coupon.revision, shippingMethodCode: 'standard', couponCodes: ['WELCOME10'], email: 'someone.real@example.com', shippingAddress: { fullName: 'Real Person', line1: '9 Real Rd' }, items: [{ sku: 'DEMO-TRAY', quantity: 9 }] };
  await step('checkout without a key', a, 'POST', '/v1/shop/checkout', { body: order, want: 400 });
  await step('stale checkout', a, 'POST', '/v1/shop/checkout', { body: { ...order, expectedRevision: 0 }, headers: { 'idempotency-key': 'e2e-0' } });
  const placed = await step('checkout', a, 'POST', '/v1/shop/checkout', { body: order, headers: { 'idempotency-key': 'e2e-1' }, want: 200 });
  await step('replay', a, 'POST', '/v1/shop/checkout', { body: order, headers: { 'idempotency-key': 'e2e-1' } });
  await step('receipt', a, 'GET', `/v1/shop/orders/${placed.code}?rt=${placed.receiptToken}`, { want: 200 });
  await step('receipt without token', a, 'GET', `/v1/shop/orders/${placed.code}`);
  await step('cart after', a, 'GET', `/v1/shop/cart/${cart.token}`);

  // the admin, with the public login
  await step('wrong password', a, 'POST', '/v1/admin/login', { body: { email: 'admin', password: 'nope' }, want: 401 });
  await step('login not JSON', a, 'POST', '/v1/admin/login', { body: '{', want: 400 });
  await step('login too large', a, 'POST', '/v1/admin/login', { body: { email: 'x'.repeat(2100) }, want: 413 });
  await step('login, same visitor', a, 'POST', '/v1/admin/login', { body: { email: ' Admin', password: 'admin' }, want: 200 });
  const adminGet = (p, o) => step(`admin ${p}`, a, 'GET', `/v1/admin/${p}`, o);
  await adminGet('inventory', { sortBy: 'sku', want: 200 });
  const people = await adminGet('customers', { sortBy: 'email', want: 200 });
  for (const p of ['me', 'dashboard', 'collections', 'locations', 'promotions', 'returns', 'activity', 'reports', 'loyalty/summary', 'loyalty/settings', 'reviews', 'reviews-settings', 'waitlist/report', 'waitlist/report.csv', 'seo/config', 'seo/sitemaps', 'blog']) await adminGet(p);
  const products = await adminGet('products', { want: 200 });
  const list = await adminGet('orders', { want: 200 });
  const find = (v) => v.items ?? v.products ?? v.orders ?? v.variants ?? v;
  const tote = find(products).find((p) => p.slug === 'everyday-tote') ?? find(products)[0];
  const detail = await adminGet(`products/${tote.id}`, { want: 200 });
  const variants = detail.variants ?? detail.product?.variants;
  if (!variants?.length) throw Error(`no variants in the product detail: ${Object.keys(detail)}`);
  // By total, not by code or time: the same sample order in both engines.
  const seeded = find(list).filter((o) => o.code !== placed.code).sort((x, y) => x.grandTotal - y.grandTotal).map((o) => o.code);
  if (seeded.length !== 3) throw Error(`sample orders: ${JSON.stringify(find(list)).slice(0, 300)}`);
  const mine = await adminGet(`orders/${placed.code}`, { want: 200 });
  await adminGet(`orders/${placed.code}/edit/context`);
  await adminGet(`orders/${placed.code}/edit/variants`);
  await adminGet(`customers/${people.items.find((c) => c.email === 'sample0@demo.invalid').id}/loyalty`, { want: 200 });
  await adminGet('export/orders/columns');
  await adminGet('export/orders', { opaque: false });
  await adminGet('export/orders.xlsx', { opaque: true });
  await adminGet('export/customers', { want: 403 });
  await adminGet('system/checklist', { want: 403 });
  await adminGet('staff', { want: 403 });
  await adminGet('settings', { want: 403 });

  // allowed changes
  const change = (n, method, p, body, o = {}) => step(`change: ${n}`, a, method, `/v1/admin/${p}`, { body, ...o });
  const made = await change('a product', 'POST', 'products', { name: 'Demo Cap', slug: 'demo-cap', status: 'active', description: 'A cap' }, { want: 200 });
  const capId = made.id ?? made.product?.id;
  const cap = await change('its variant', 'POST', `products/${capId}/variants`, { sku: 'DEMO-CAP', name: 'Cap', price: 1500, onHand: 4 }, { want: 200 });
  const capVariant = cap.id ?? cap.variant?.id;
  await change('rename', 'PATCH', `products/${capId}`, { name: 'Demo Cap Two', tags: ['demo'] }, { want: 200 });
  await change('price', 'PATCH', `variants/${capVariant}`, { price: 1600, salePrice: 1400 }, { want: 200 });
  await change('stock', 'PATCH', `variants/${capVariant}/stock`, { onHand: 7, expectedOnHand: 4 }, { want: 200 });
  await change('stale stock', 'PATCH', `variants/${capVariant}/stock`, { onHand: 9, expectedOnHand: 4 });
  await change('incoming', 'PATCH', `variants/${capVariant}/incoming`, { incoming: 5, backorderLabel: 'March' }, { want: 200 });
  await change('receive', 'POST', `variants/${capVariant}/stock/receive`, { quantity: 5 }, { want: 200 });
  const promo = await change('a discount', 'POST', 'promotions', { code: 'CAPS20', type: 'percentage', value: 20 }, { want: 200 });
  const promoId = promo?.id ?? promo?.promotion?.id;
  await change('switch it off', 'PATCH', `promotions/${promoId}`, { enabled: false }, { want: 200 });
  await change('delete it', 'DELETE', `promotions/${promoId}`, undefined, { want: 200 });
  const post = await change('a post', 'POST', 'blog', { title: 'Hello', slug: 'hello', body: '<p>Hi<script>x()</script></p>', isPublished: true }, { want: 200 });
  const postId = post?.id ?? post?.post?.id;
  await change('edit the post', 'PATCH', `blog/${postId}`, { title: 'Hello again' }, { want: 200 });
  await step('shop: the post', a, 'GET', '/v1/shop/blog/hello');
  await change('delete the post', 'DELETE', `blog/${postId}`, undefined, { want: 200 });
  await change('points', 'PUT', 'loyalty/settings', { enabled: true, earnRatePerDollar: 2, pointsPerDollarOff: 10, minRedeemPoints: 0, maxRedeemPercentOfSubtotal: null, expiryDays: null }, { want: 200 });
  await change('review settings', 'PUT', 'reviews-settings', { enabled: false }, { want: 200 });
  await change('approve a missing review', 'POST', 'reviews/00000000-0000-4000-8000-000000000000/approve', {});
  const line = (mine.lines ?? mine.order?.lines)?.[0];
  const ops = [{ op: 'set_quantity', lineId: line?.id, quantity: (line?.quantity ?? 0) + 1 }];
  const preview = await change('preview an edit', 'POST', `orders/${placed.code}/edit/preview`, { ops }, { want: 200 });
  const total = preview?.after?.grandTotal ?? preview?.grandTotal ?? preview?.totals?.grandTotal ?? 0;
  const commit = { ops, expectedGrandTotal: total, idempotencyKey: 'edit-1', settlement: { type: 'leave_due' }, notifyCustomer: true, reason: 'e2e' };
  await change('commit it', 'POST', `orders/${placed.code}/edit/commit`, commit, { want: 409 });
  // What the admin screen really sends: with the preview's hash the edit is made.
  await change('commit as the admin sends it', 'POST', `orders/${placed.code}/edit/commit`, { ...commit, previewAcceptanceHash: preview.previewAcceptanceHash }, { want: 200 });
  await change('address', 'PUT', `orders/${seeded[0]}/address`, { kind: 'shipping', address: { line1: '2 Demo Avenue', city: 'Sample City', country: 'US', province: 'CA', postalCode: '90001' } }, { want: 200 });
  await change('fulfil', 'POST', `orders/${seeded[1]}/fulfill`, { state: 'Shipped', trackingCode: 'T1', carrier: 'UPS' }, { want: 200 });
  await change('refund', 'POST', `orders/${seeded[2]}/refund`, { amount: 100, reason: 'e2e', idempotencyKey: 'r1' }, { want: 200 });
  await change('cancel a paid order', 'POST', `orders/${seeded[0]}/cancel`, {}, { want: 409 });
  await change('archive the variant', 'DELETE', `variants/${capVariant}`, undefined, { want: 200 });
  await change('archive the product', 'DELETE', `products/${capId}`, undefined, { want: 200 });
  await adminGet('orders');

  // refused changes
  const no = (n, method, p, body, o = {}) => step(`refused: ${n}`, a, method, p, { body, want: 403, ...o });
  await no('system', 'POST', '/v1/admin/system/publish', {});
  await no('step-up', 'POST', '/v1/admin/step-up', {});
  await no('staff', 'POST', '/v1/admin/staff', {});
  await no('gateway', 'PUT', '/v1/admin/settings/payments', {});
  await no('upload', 'POST', '/v1/admin/assets', {});
  await no('shop account', 'POST', '/v1/shop/auth/register', {});
  await no('review delete', 'DELETE', '/v1/admin/reviews/00000000-0000-4000-8000-000000000000', {});
  await no('options', 'OPTIONS', '/v1/admin/me', undefined);
  await no('wrong CSRF', 'POST', '/v1/shop/cart', { items: [] }, { headers: { 'x-csrf-token': 'wrong' } });
  await no('no CSRF', 'POST', '/v1/shop/cart', { items: [] }, { headers: { 'x-csrf-token': null } });
  await no('wrong origin', 'POST', '/v1/shop/cart', { items: [] }, { headers: { origin: 'https://evil.example' } });
  await no('no origin', 'POST', '/v1/shop/cart', { items: [] }, { headers: { origin: null } });
  await no('null origin', 'POST', '/v1/shop/cart', { items: [] }, { headers: { origin: 'null' } });
  await step('refused: bad bearer beside a good cookie', a, 'GET', '/v1/admin/me', { headers: { authorization: 'Bearer nope' }, want: 401 });
  await step('refused: bad body', a, 'PATCH', `/v1/admin/products/${tote.id}`, { body: { name: '<b>' }, want: 400 });
  await step('refused: refund now', a, 'POST', `/v1/admin/orders/${placed.code}/edit/commit`, { body: { ops, expectedGrandTotal: 1, idempotencyKey: 'x', settlement: { type: 'refund_now' } }, want: 400 });
  await step('limiter does not trust the client', a, 'GET', '/v1/shop/config', { headers: { 'x-real-ip': '203.0.113.200' }, want: 200 });

  // a second visitor, natively
  const b = actor('127.0.0.1');
  const login = await step('native login', b, 'POST', '/v1/admin/login', { body: { email: 'admin', password: 'admin', returnToken: true }, headers: { origin: null }, want: 200 });
  await step('native without returnToken', b, 'POST', '/v1/admin/login', { body: { email: 'admin', password: 'admin' }, headers: { origin: null }, want: 403 });
  await step('native with fetch metadata', b, 'POST', '/v1/admin/login', { body: { email: 'admin', password: 'admin', returnToken: true }, headers: { origin: null, 'sec-fetch-site': 'none' }, want: 403 });
  const bearer = { authorization: `Bearer ${login.token}`, origin: null };
  await step('bearer me', b, 'GET', '/v1/admin/me', { headers: bearer, want: 200 });
  await step('bearer change', b, 'POST', '/v1/admin/products', { body: { name: 'B', slug: 'b-only', status: 'draft' }, headers: bearer, want: 200 });
  await step('the other visitor\'s order', b, 'GET', `/v1/admin/orders/${placed.code}`, { headers: bearer });
  await step('the other visitor\'s cart', b, 'GET', `/v1/shop/cart/${cart.token}`, { headers: bearer, want: 404 });
  await step('the other visitor\'s product', b, 'PATCH', `/v1/admin/products/${tote.id}`, { body: { name: 'taken' }, headers: bearer });
  snapshots.mid = rows(`${arm}-mid`);
  await step('logout', b, 'POST', '/v1/admin/logout', { headers: bearer, want: 200 });
  await step('after logout', b, 'GET', '/v1/admin/me', { headers: bearer, want: 401 });

  // reset
  await step('reset without CSRF', a, 'POST', '/demo/reset', { body: {}, headers: { 'x-csrf-token': null }, want: 403 });
  const old = { ...a.cookies };
  await step('reset', a, 'POST', '/demo/reset', { body: {}, want: 200 });
  await step('after reset', { ...actor(), cookies: old }, 'GET', '/v1/admin/me', { want: 401 });
  await step('readyz after reset', anon(), 'GET', '/v1/readyz', { want: 200 });
  snapshots.reset = rows(`${arm}-reset`);

  // the cap: fill up with empty visitor stores
  const c = actor();
  await step('a visitor to expire', c, 'POST', '/demo/session', { body: {}, want: 200 });
  const count = Number(sql(DB, `SELECT count(*) FROM store WHERE config->>'demoSession'='1'`));
  sql(DB, `INSERT INTO store(slug,name,currency,config) SELECT 'demo-v-'||md5(n::text),'filler','USD',jsonb_build_object('demo',true,'demoSession',1,'expiresAt','2090-01-01T00:00:00.000Z') FROM generate_series(1,${40 - count}) n`);
  await step('readyz full', anon(), 'GET', '/v1/readyz', { want: 200 });
  await step('cap: session', actor(), 'POST', '/demo/session', { body: {}, want: 400 });
  await step('cap: page', actor(), 'GET', '/shop', { want: 503 });
  await step('cap: native login', actor(), 'POST', '/v1/admin/login', { body: { email: 'admin', password: 'admin', returnToken: true }, headers: { origin: null }, want: 400 });
  sql(DB, `DELETE FROM store WHERE name='filler'`);

  // expiry and cleanup: the store's time passes, then the minute's cleanup removes it
  sql(DB, `UPDATE store SET config=jsonb_set(config,'{expiresAt}','"2000-01-01T00:00:00.000Z"') WHERE slug='${who && sql(DB, `SELECT slug FROM store WHERE config->>'demoSession'='1' ORDER BY config->>'expiresAt' DESC LIMIT 1`)}'`);
  await step('expired session', c, 'GET', '/demo/session', { want: 401 });
  await step('expired read', c, 'GET', '/v1/shop/config', { want: 401 });
  await step('expired change', c, 'POST', '/v1/shop/cart', { body: { items: [] }, want: 403 });
  const before = Number(sql(DB, 'SELECT count(*) FROM store'));
  for (let i = 0; i < 80 && Number(sql(DB, 'SELECT count(*) FROM store')) === before; i++) await sleep(1000);
  if (Number(sql(DB, 'SELECT count(*) FROM store')) !== before - 1) throw Error(`${arm}: cleanup did not remove the expired visitor`);
  await step('readyz after cleanup', anon(), 'GET', '/v1/readyz', { want: 200 });

  // a store that could take money stops readiness
  sql(DB, `UPDATE store SET config=jsonb_set(config,'{payments,cod}','true') WHERE slug='demo'`);
  await step('readyz unsafe', anon(), 'GET', '/v1/readyz', { want: 400 });
  sql(DB, `UPDATE store SET config=jsonb_set(config,'{payments,cod}','false') WHERE slug='demo'`);

  // the request cap, by the address the proxy reports
  let last;
  for (let i = 0; i <= 1200; i++) last = await send(anon(), 'GET', '/robots.txt', { headers: { 'x-real-ip': '203.0.113.5' } });
  answers.push({ name: '1201st request of one address', request: 'GET /robots.txt', status: last.status, headers: JSON.stringify(last.headers), body: last.raw.toString() });
  await step('another address', anon(), 'GET', '/robots.txt', { headers: { 'x-real-ip': '203.0.113.6' }, want: 200 });

  // the storefront is gone
  storefront.closeAllConnections();
  await new Promise((ok) => storefront.close(ok));
  await step('storefront down', a, 'GET', '/build/q.js', { want: 502 });
  snapshots.end = rows(`${arm}-end`);
  writeFileSync(`${OUT_DIR}/answers-${arm}.json`, JSON.stringify(answers, null, 1));
  return { answers, snapshots };
}

mkdirSync(OUT_DIR, { recursive: true });
const result = {};
try {
  baseline();
  for (const arm of (process.env.ARMS ?? 'ts,go').split(',')) {
    rmSync(`${OUT_DIR}/${arm}`, { recursive: true, force: true });
    await refusals(arm);
    await listen();
    const p = await start(arm);
    try { result[arm] = await journey(arm); } finally { await stop(p); if (storefront.listening) { storefront.closeAllConnections(); await new Promise((ok) => storefront.close(ok)); } }
    drop(DB); made = false;
  }
} finally {
  if (made) drop(DB);
  drop(SEEDED);
}

const { ts, go } = result;
if (!ts || !go) process.exit(0);
let mismatches = 0, rowCount = 0;
if (ts.answers.length !== go.answers.length) { mismatches++; console.log(`DIFF request count ts=${ts.answers.length} go=${go.answers.length}`); }
ts.answers.forEach((x, i) => {
  const y = go.answers[i] ?? {}, d = [];
  for (const k of ['name', 'request', 'status', 'headers', 'body', 'badLength']) if (x[k] !== y[k]) {
    const a = String(x[k]), b = String(y[k]); let at = 0; while (at < a.length && a[at] === b[at]) at++;
    d.push(`${k} differs at ${at}\n      ts=${a.slice(Math.max(0, at - 100), at + 200)}\n      go=${b.slice(Math.max(0, at - 100), at + 200)}`);
  }
  if (d.length) { mismatches++; console.log(`DIFF ${i} ${x.name}\n    ${d.join('\n    ')}`); }
});
for (const at of Object.keys(ts.snapshots)) {
  for (const table of Object.keys(ts.snapshots[at])) {
    const a = ts.snapshots[at][table], b = go.snapshots[at][table] ?? [];
    rowCount += a.length;
    if (JSON.stringify(a) !== JSON.stringify(b)) {
      mismatches++;
      const only = (l, r) => { const left = [...r]; return l.filter((v) => { const i = left.indexOf(v); if (i < 0) return true; left.splice(i, 1); return false; }); };
      console.log(`DIFF rows ${at} ${table}: ts=${a.length} go=${b.length}\n    ts only: ${only(a, b).slice(0, 2).join('\n             ').slice(0, 900)}\n    go only: ${only(b, a).slice(0, 2).join('\n             ').slice(0, 900)}`);
    }
  }
}
console.log(`${ts.answers.length} requests to each engine, ${rowCount} rows, ${mismatches} mismatches`);
process.exit(mismatches ? 1 : 0);
