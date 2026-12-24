#!/usr/bin/env node
// Small-server baseline of the Go engine and PostgreSQL, on loopback with synthetic data only.
//
//   taskset -c 0-2 node scripts/perf/run.mjs --engine <sellright-engine> --out <empty dir outside the repo> [--cpu 3]
//
// It needs the sandbox cluster on 127.0.0.1:55432 with sr_template_test (all SQL goes through db.sh), and starts its own
// stand-ins for Stripe and SMTP. It creates perf_base_test and perf_scale_test, turns durability on for the run, and puts
// both back at the end. The engine (`worker`: API and jobs in one process, as the installer runs it) is pinned to --cpu.
// The result is <out>/results.json and <out>/explain-*.txt (candidates.mjs reads those). --smoke 0.1 shortens every
// window, to try the script out. If the run is killed hard, undo with:
//   db.sh durability-off perf_base_test fsync synchronous_commit full_page_writes; db.sh drop perf_base_test
import { spawn, execFileSync } from 'node:child_process';
import http from 'node:http';
import net from 'node:net';
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const args = Object.fromEntries(process.argv.slice(2).join(' ').split('--').filter(Boolean).map((a) => a.trim().split(/\s+/)));
if (!args.engine || !args.out) throw new Error('usage: run.mjs --engine <binary> --out <dir> [--cpu 3] [--pgdata <dir>]');
const ENGINE = path.resolve(args.engine);
const OUT = path.resolve(args.out);
const CPU = String(args.cpu ?? 3);
const PGDATA = args.pgdata ?? process.env.PGDATA ?? '';
if (!PGDATA) throw new Error('set PGDATA (or --pgdata) to the data directory of the sandbox cluster');
const PG_LOG = args.pglog ?? path.join(PGDATA, '..', 'server.log');
const PORT = Number(args.port ?? 39901);
const F = Number(args.smoke ?? 1); // --smoke 0.1 shortens every window, to try the script out
const PROVIDER_MS = 150; // fixed answer time of the fake Stripe
const SMTP_MS = 100; // fixed time the fake relay takes to accept a message
const BASE = 'perf_base_test';
const SCALE = 'perf_scale_test';
const DB_SH = path.join(here, 'db.sh');
fs.mkdirSync(OUT, { recursive: true });

const db = (...a) => execFileSync(DB_SH, a.map(String), { encoding: 'utf8', maxBuffer: 64 << 20, stdio: ['ignore', 'pipe', 'pipe'] }).trim();
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
const rnd = (n) => Math.floor(Math.random() * n);
const pick = (a) => a[rnd(a.length)];
let ipSeq = 0;
// Each shopper request names its own address: the engine trusts x-real-ip from loopback, as it would from its proxy.
const nextIP = () => { ipSeq++; return `10.${(ipSeq >> 16) & 255}.${(ipSeq >> 8) & 255}.${ipSeq & 255}`; };
const log = (...m) => console.log(new Date().toISOString().slice(11, 19), ...m);

// ── stand-ins ──
const intents = new Map();
const fakeCalls = { stripe: 0, smtp: 0 };
const stripe = http.createServer((req, res) => {
  let body = '';
  req.on('data', (d) => { body += d; });
  req.on('end', () => setTimeout(() => {
    fakeCalls.stripe++;
    const url = new URL(req.url, 'http://x');
    const p = url.pathname.replace(/^\/api\.stripe\.com/, '');
    const send = (o) => { res.writeHead(200, { 'content-type': 'application/json' }); res.end(JSON.stringify(o)); };
    if (req.method === 'POST' && p === '/v1/payment_intents') {
      const f = new URLSearchParams(body);
      const id = `pi_perf_${crypto.randomBytes(8).toString('hex')}`;
      const metadata = {};
      for (const [k, v] of f) { const m = k.match(/^metadata\[(.+)\]$/); if (m) metadata[m[1]] = v; }
      const pi = { id, object: 'payment_intent', amount: Number(f.get('amount')), currency: f.get('currency'), status: 'requires_payment_method',
        metadata, client_secret: `${id}_secret_perf`, latest_charge: null, last_payment_error: null };
      intents.set(id, pi);
      return send(pi);
    }
    if (p === '/v1/payment_intents/search') return send({ object: 'search_result', data: [], has_more: false });
    const m = p.match(/^\/v1\/payment_intents\/(pi_perf_\w+)$/);
    if (m && intents.has(m[1])) { // the shopper's confirmation is taken as done once the engine asks
      const pi = intents.get(m[1]);
      return send({ ...pi, status: 'succeeded', latest_charge: { id: `ch_${pi.id}`, object: 'charge', payment_method_details: { card: { brand: 'visa', last4: '4242' } } } });
    }
    res.writeHead(404, { 'content-type': 'application/json' });
    res.end('{"error":{"type":"invalid_request_error","code":"resource_missing","message":"No such object"}}');
  }, PROVIDER_MS));
});
const smtp = net.createServer((s) => {
  let data = false, buf = '';
  s.on('error', () => {});
  s.write('220 perf.invalid ESMTP\r\n');
  s.on('data', (d) => {
    buf += d;
    for (let i; (i = buf.indexOf('\r\n')) >= 0;) {
      const line = buf.slice(0, i);
      buf = buf.slice(i + 2);
      if (data) {
        if (line === '.') { data = false; fakeCalls.smtp++; setTimeout(() => s.write('250 ok\r\n'), SMTP_MS); }
      } else if (/^EHLO|^HELO/i.test(line)) s.write('250 perf.invalid\r\n');
      else if (/^DATA/i.test(line)) { data = true; s.write('354 go\r\n'); } else if (/^QUIT/i.test(line)) s.end('221 bye\r\n');
      else s.write('250 ok\r\n');
    }
  });
});

// ── HTTP client ──
const agent = new http.Agent({ keepAlive: true, maxSockets: 128 });
function call(method, url, { headers = {}, body } = {}) {
  const started = performance.now();
  return new Promise((resolve) => {
    const data = body === undefined ? null : JSON.stringify(body);
    const r = http.request({ host: '127.0.0.1', port: PORT, method, path: url, agent,
      headers: { 'x-store-slug': 'phase0-shop', ...(data ? { 'content-type': 'application/json', 'content-length': Buffer.byteLength(data) } : {}), ...headers } }, (res) => {
      const chunks = [];
      res.on('data', (d) => chunks.push(d));
      res.on('end', () => {
        const raw = Buffer.concat(chunks).toString();
        let json = null;
        try { json = JSON.parse(raw); } catch { /* not JSON */ }
        resolve({ status: res.statusCode, json, bytes: raw.length, ms: performance.now() - started });
      });
    });
    r.setTimeout(180_000, () => r.destroy(new Error('client timeout')));
    r.on('error', (e) => resolve({ status: 0, json: { code: e.code ?? e.message }, bytes: 0, ms: performance.now() - started }));
    r.end(data);
  });
}

// ── recording ──
class Recorder {
  steps = new Map();
  add(step, res, ms) {
    let s = this.steps.get(step);
    if (!s) this.steps.set(step, s = { lat: [], errors: {}, bytes: 0 });
    s.bytes += res.bytes;
    if (res.status >= 200 && res.status < 300) s.lat.push(ms);
    else {
      const why = res.json?.code ?? res.json?.error?.code ?? res.json?.message ?? res.json?.error ?? '';
      const k = `${res.status} ${typeof why === 'string' ? why : JSON.stringify(why)}`.slice(0, 160);
      s.errors[k] = (s.errors[k] ?? 0) + 1;
    }
  }
  summary() {
    return Object.fromEntries([...this.steps].map(([name, s]) => {
      const l = s.lat.sort((a, b) => a - b);
      const q = (p) => (l.length ? +l[Math.min(l.length - 1, Math.ceil(p * l.length) - 1)].toFixed(1) : null);
      const bad = Object.values(s.errors).reduce((a, b) => a + b, 0);
      return [name, { ok: l.length, p50: q(0.5), p95: q(0.95), max: q(1), errors: s.errors, avgBytes: Math.round(s.bytes / (l.length + bad)) }];
    }));
  }
}
// Fixed arrival rate, whatever the server does; the first request's latency counts from when it was due.
async function openLoop(rate, seconds, fn) {
  const n = Math.round(rate * seconds), t0 = performance.now() + 20, all = [];
  for (let i = 0; i < n; i++) {
    const due = t0 + (i * 1000) / rate;
    const wait = due - performance.now();
    if (wait > 0) await sleep(wait);
    all.push(fn(i, due));
  }
  await Promise.all(all);
}
const timed = (rec, step, due) => (res) => { rec.add(step, res, due === undefined ? res.ms : performance.now() - due); return res; };

// ── journeys ──
let data; // slugs, skus, collections, codes
let admin; // headers
const shopper = () => ({ 'x-real-ip': nextIP() });
const get = (rec, step, url, due, headers = shopper()) => call('GET', url, { headers }).then(timed(rec, step, due));
const NOUNS = ['jacket', 'shirt', 'hoodie', 'trouser', 'cap', 'beanie', 'glove', 'scarf', 'vest', 'parka', 'sock', 'belt'];
const address = (i) => ({ fullName: `Perf Buyer ${i}`, line1: `${i} Synthetic Way`, city: 'Testville', province: 'CA', postalCode: '90000', country: 'US', phone: '5550100' });
const J = {
  shop_list: (rec, i, due) => get(rec, 'shop_list', `/v1/shop/catalog/products?limit=24&offset=${i % 10 < 7 ? 0 : 24 * rnd(40)}`, due),
  collection: (rec, i, due) => get(rec, 'collection_facet', `/v1/shop/catalog/products?limit=24&collectionSlug=perf-c${1 + rnd(12)}`, due),
  product: (rec, i, due) => get(rec, 'product', `/v1/shop/catalog/products/${pick(data.slugs)}`, due),
  search: (rec, i, due) => get(rec, 'search', `/v1/shop/catalog/search?term=${pick(NOUNS)}&take=24`, due),
  search_facet: (rec, i, due) => get(rec, 'search_instock_facet', `/v1/shop/catalog/search?term=${pick(NOUNS)}&take=24&inStock=true&collectionSlug=perf-c${1 + rnd(12)}`, due),
  stock: (rec, i, due) => get(rec, 'stock', `/v1/shop/catalog/products/${pick(data.slugs)}/stock`, due),
  async cart(rec, i, due) {
    const headers = shopper();
    const items = [{ sku: pick(data.skus), quantity: 1 }, { sku: pick(data.skus), quantity: 2 }];
    await call('POST', '/v1/shop/cart/estimate', { headers, body: { items, shippingMethodCode: 'e2e-flat', shipCountry: 'US' } }).then(timed(rec, 'quote_estimate', due));
    const made = await call('POST', '/v1/shop/cart', { headers, body: { items } }).then(timed(rec, 'cart_create'));
    const token = made.status < 300 ? made.json?.token ?? made.json?.cart?.token : null;
    if (token) await get(rec, 'cart_quote_read', `/v1/shop/cart/${token}?includeShippingMethods=1&shipCountry=US`, undefined, headers);
  },
  async order(rec, i, due) {
    const headers = shopper();
    const n = ipSeq;
    const placed = await call('POST', '/v1/shop/checkout', { headers: { ...headers, 'idempotency-key': crypto.randomUUID() },
      body: { items: [{ sku: pick(data.skus), quantity: 1 }, { sku: pick(data.skus), quantity: 1 }], email: `buyer${n}@perf.invalid`, shippingMethodCode: 'e2e-flat', shippingAddress: address(n) },
    }).then(timed(rec, 'checkout', due));
    const { code, receiptToken } = placed.json ?? {};
    if (placed.status !== 200 || !receiptToken) return;
    const own = { ...headers, 'x-receipt-token': receiptToken };
    const intent = await call('POST', `/v1/shop/orders/${code}/payment-intent`, { headers: own }).then(timed(rec, 'payment_intent(fake)'));
    if (!intent.json?.intentId) return;
    await call('POST', `/v1/shop/orders/${code}/pay`, { headers: own, body: { method: 'stripe', token: intent.json.intentId } }).then(timed(rec, 'pay_verify(fake)'));
  },
  admin_list: (rec, i, due) => get(rec, 'admin_orders', `/v1/admin/orders?page=${1 + (i % 3)}`, due, admin),
  admin_tab: (rec, i, due) => get(rec, 'admin_orders_tab_tofulfil', '/v1/admin/orders?tab=tofulfil', due, admin),
  admin_counts: (rec, i, due) => get(rec, 'admin_tab_counts', '/v1/admin/orders/tab-counts', due, admin),
  admin_search: (rec, i, due) => get(rec, 'admin_orders_search', `/v1/admin/orders?q=shopper${1 + rnd(8000)}%40`, due, admin),
};
// [journey, arrivals per second, seconds]: at least 30 samples each.
const ISOLATED = [['shop_list', 10, 15], ['collection', 8, 12], ['product', 10, 15], ['search', 5, 12], ['search_facet', 5, 12], ['stock', 10, 12], ['cart', 3, 14], ['order', 1, 40],
  ['admin_list', 2, 20], ['admin_tab', 1, 32], ['admin_counts', 1, 32], ['admin_search', 1, 32]];
const MIX = [['shop_list', 3], ['collection', 1], ['product', 4], ['search', 1], ['search_facet', 0.5], ['stock', 5], ['cart', 1], ['order', 0.8], ['admin_list', 0.4], ['admin_tab', 0.4], ['admin_counts', 0.4]];

// ── processes ──
const read = (p) => { try { return fs.readFileSync(p, 'utf8'); } catch { return ''; } };
const statTicks = (pid) => { const s = read(`/proc/${pid}/stat`); if (!s) return null; const f = s.slice(s.lastIndexOf(')') + 2).split(' '); return Number(f[11]) + Number(f[12]); };
const runq = (pid) => { // [ns on a CPU, ns waiting for one], all threads
  let on = 0, wait = 0, tasks = [];
  try { tasks = fs.readdirSync(`/proc/${pid}/task`); } catch { return [0, 0]; }
  for (const t of tasks) { const [a, b] = read(`/proc/${pid}/task/${t}/schedstat`).split(' '); on += Number(a) || 0; wait += Number(b) || 0; }
  return [on, wait];
};
const kb = (text, key) => Number(text.match(new RegExp(`^${key}:\\s+(\\d+)`, 'm'))?.[1] ?? 0);
const postmaster = Number(read(path.join(PGDATA, 'postmaster.pid')).split('\n')[0]);
const pgChildren = () => read(`/proc/${postmaster}/task/${postmaster}/children`).trim().split(' ').filter(Boolean).map(Number);
const cpuBusy = () => { const f = read('/proc/stat').split('\n').find((l) => l.startsWith(`cpu${CPU} `)).split(/\s+/).slice(1).map(Number); return { idle: f[3] + f[4], all: f.slice(0, 8).reduce((a, b) => a + b, 0) }; };
const psiSome = () => Number(read('/proc/pressure/cpu').match(/^some .*total=(\d+)/m)?.[1] ?? 0);

let engine = null, sampler = null, monitor = null, samples = [];
const mine = new Map(); // backend pid of this database -> {last} CPU ticks
const series = []; // {t, engineRss, pgPssShared, pgPssMine, mineN, otherN}

function engineEnv(dbName) {
  return { PATH: '/usr/bin:/bin', HOME: OUT, NODE_ENV: 'test', HOST: '127.0.0.1', PORT: String(PORT), JOBS_ENABLED: '1',
    DATABASE_URL: `postgres://sellright_app@127.0.0.1:55432/${dbName}`, STOREFRONT_URL: 'http://localhost:4300', METRICS_ACCESS: 'loopback', RATE_LIMIT_BACKEND: 'postgres',
    STRIPE_SECRET_KEY_TEST: 'sk_test_perf_fake', STRIPE_PUBLISHABLE_KEY_TEST: 'pk_test_perf_fake', STRIPE_WEBHOOK_SECRET_TEST: 'whsec_perf_fake',
    HARNESS_FAKE_PROVIDER: `http://127.0.0.1:${stripe.address().port}`, SMTP_ENABLED: 'true', SMTP_HOST: '127.0.0.1', SMTP_PORT: String(smtp.address().port), SMTP_FROM: 'shop@perf.invalid',
    ASSET_DIR: path.join(OUT, 'assets'), DOWNLOAD_DIR: path.join(OUT, 'downloads'), DOWNLOAD_URL_SECRET: crypto.randomBytes(24).toString('hex') };
}
async function startEngine(dbName, extra = {}) {
  const t0 = performance.now();
  const logFile = fs.openSync(path.join(OUT, 'engine.log'), 'a');
  engine = spawn('taskset', ['-c', CPU, ENGINE, 'worker'], { cwd: OUT, env: { ...engineEnv(dbName), ...extra }, stdio: ['ignore', logFile, logFile] });
  fs.closeSync(logFile);
  for (;;) {
    if (!alive(engine)) throw new Error(`engine exited ${engine.exitCode ?? engine.signalCode}; see engine.log`);
    const r = await call('GET', '/v1/readyz');
    if (r.status === 200) return performance.now() - t0;
    if (performance.now() - t0 > 60_000) throw new Error('engine not ready in 60 s');
    await sleep(10);
  }
}
const alive = (e) => e.exitCode === null && e.signalCode === null;
async function stopEngine() {
  const e = engine;
  if (!e || !alive(e)) return;
  const gone = new Promise((r) => e.once('exit', r));
  e.kill('SIGTERM');
  const hard = setTimeout(() => e.kill('SIGKILL'), 15_000);
  await gone;
  clearTimeout(hard);
  agent.destroy();
}
function startSampling(dbName) {
  sampler = spawn(DB_SH, ['sample', dbName], { stdio: ['ignore', 'pipe', 'inherit'] });
  let buf = '';
  sampler.stdout.on('data', (d) => {
    buf += d;
    const lines = buf.split('\n');
    buf = lines.pop();
    for (const l of lines) {
      const f = l.split('|');
      if (f.length < 12) continue;
      const s = { t: Number(f[0]), at: Date.now(), pid: Number(f[1]), user: f[2], app: f[3], state: f[4], wet: f[5], we: f[6], xact: Number(f[7]), blockers: Number(f[8]), query: f.slice(9, -2).join('|'), outbox: Number(f.at(-2)), outboxAge: Number(f.at(-1)) };
      if (s.user !== 'sellright_app') continue;
      samples.push(s);
      if (!mine.has(s.pid)) mine.set(s.pid, { last: 0 });
    }
  });
  let tick = 0;
  monitor = setInterval(() => {
    for (const [pid, m] of mine) { const c = statTicks(pid); if (c !== null) m.last = c; }
    if (tick++ % 5) return;
    const p = { t: Date.now(), engineRss: kb(read(`/proc/${engine?.pid}/status`), 'VmRSS'), pgShared: 0, pgMine: 0, mineN: 0 };
    for (const pid of [postmaster, ...pgChildren()]) {
      const pss = kb(read(`/proc/${pid}/smaps_rollup`), 'Pss');
      const cmd = read(`/proc/${pid}/cmdline`);
      if (cmd.includes(`sellright_app ${dbName} `)) { p.pgMine += pss; p.mineN++; } else if (!/postgres: \S+ \S+_test /.test(cmd)) p.pgShared += pss; // other databases' backends are not ours
    }
    series.push(p);
  }, 200);
}
function stopSampling() {
  clearInterval(monitor);
  if (sampler) sampler.kill('SIGTERM');
  sampler = null;
}

// Measures what one window of load cost, beside what the client saw.
async function window_(name, dbName, run) {
  db('reset', dbName);
  const rec = new Recorder();
  const before = { t: Date.now(), engine: statTicks(engine.pid), runq: runq(engine.pid), cpu: cpuBusy(), psi: psiSome(), backends: new Map([...mine.keys()].map((p) => [p, statTicks(p)])), fake: { ...fakeCalls } };
  await run(rec);
  if (!alive(engine)) throw new Error(`engine gone during ${name}: ${engine.exitCode ?? engine.signalCode}`);
  const seconds = (Date.now() - before.t) / 1000;
  const cpu = cpuBusy(), rq = runq(engine.pid);
  let dbTicks = 0;
  for (const [pid, m] of mine) {
    const now = statTicks(pid) ?? m.last;
    const from = before.backends.get(pid);
    if (before.backends.has(pid)) dbTicks += Math.max(0, (now ?? 0) - (from ?? now ?? 0)); else dbTicks += now;
  }
  const within = samples.filter((s) => s.at >= before.t);
  const byTime = new Map(), waits = {}, locks = [], appMax = {}, appState = {};
  let longestXact = 0, outboxMax = 0, outboxAgeMax = 0;
  for (const s of within) {
    let tickSet = byTime.get(s.t);
    if (!tickSet) byTime.set(s.t, tickSet = []);
    tickSet.push(s);
    if (s.state === 'active' && s.wet && s.wet !== 'Client') waits[`${s.wet}:${s.we}`] = (waits[`${s.wet}:${s.we}`] ?? 0) + 1;
    if (s.blockers > 0) locks.push({ we: s.we, app: s.app, xact: s.xact, query: s.query });
    longestXact = Math.max(longestXact, s.xact);
    outboxMax = Math.max(outboxMax, s.outbox);
    outboxAgeMax = Math.max(outboxAgeMax, s.outboxAge);
  }
  for (const tickSet of byTime.values()) {
    const count = {}, active = {};
    for (const s of tickSet) { count[s.app] = (count[s.app] ?? 0) + 1; if (s.state !== 'idle') active[s.app] = (active[s.app] ?? 0) + 1; }
    for (const [a, n] of Object.entries(count)) appMax[a] = Math.max(appMax[a] ?? 0, n);
    for (const [a, n] of Object.entries(active)) appState[a] = Math.max(appState[a] ?? 0, n);
  }
  const mem = series.filter((p) => p.t >= before.t);
  const max = (k) => Math.round(Math.max(0, ...mem.map((p) => p[k])) / 1024);
  const requests = [...rec.steps.values()].reduce((a, s) => a + s.lat.length + Object.values(s.errors).reduce((x, y) => x + y, 0), 0);
  const stmts = JSON.parse(db('dump', dbName));
  const out = {
    name, seconds: +seconds.toFixed(1), requests, steps: rec.summary(),
    cpu: { engineCpuS: (statTicks(engine.pid) - before.engine) / 100, backendsCpuS: dbTicks / 100, engineWaitedForCpuS: +((rq[1] - before.runq[1]) / 1e9).toFixed(2),
      pinnedCpuBusyPct: Math.round(100 * (1 - (cpu.idle - before.cpu.idle) / (cpu.all - before.cpu.all))), boxCpuPressurePct: +((psiSome() - before.psi) / (seconds * 1e4)).toFixed(1) },
    pg: { statements: stmts.total, top: stmts.top, connectionsMaxByApp: appMax, busyMaxByApp: appState, newBackends: [...mine.keys()].filter((p) => !before.backends.has(p)).length, waitSamples: waits, blockedSamples: locks.length, blocked: locks.slice(0, 5), longestXactS: longestXact },
    memMB: { engineRssMax: max('engineRss'), pgSharedPssMax: max('pgShared'), pgOwnBackendsPssMax: max('pgMine') },
    outbox: { maxWaiting: outboxMax, oldestS: outboxAgeMax }, fakes: { stripe: fakeCalls.stripe - before.fake.stripe, smtp: fakeCalls.smtp - before.fake.smtp },
  };
  const short = Object.entries(out.steps).map(([k, v]) => `${k} n=${v.ok} p50=${v.p50} p95=${v.p95}${Object.keys(v.errors).length ? ` errors=${JSON.stringify(v.errors)}` : ''}`).join('; ');
  log(name, short, `| engine ${out.cpu.engineCpuS}s db ${out.cpu.backendsCpuS}s waited ${out.cpu.engineWaitedForCpuS}s`);
  return out;
}

// pgxpool's own waiting counters, sampled from the engine while a window runs.
async function withPoolGauges(run) {
  const worst = {};
  let on = true;
  const loop = (async () => {
    while (on) {
      const r = await call('GET', '/v1/readyz');
      for (const [name, g] of Object.entries(r.json?.pools ?? {})) {
        const w = worst[name] ??= { max: g.max, total: 0, busy: 0, waiting: 0, samplesWithWaiting: 0, samples: 0 };
        w.total = Math.max(w.total, g.total); w.busy = Math.max(w.busy, g.total - g.idle); w.waiting = Math.max(w.waiting, g.waiting);
        w.samples++; if (g.waiting > 0) w.samplesWithWaiting++;
      }
      await sleep(250);
    }
  })();
  await run();
  on = false;
  await loop;
  return worst;
}
async function measured(name, dbName, run) {
  let gauges;
  const out = await window_(name, dbName, async (rec) => { gauges = await withPoolGauges(() => run(rec)); });
  out.pools = gauges;
  return out;
}

function prepare(dbName, products, customers, orders) {
  db('drop', dbName);
  db('create', dbName);
  const counts = db('seed', dbName, products, 6, customers, orders);
  log(dbName, counts.replace(/\n/g, ', '));
  return Object.fromEntries(counts.split('\n').map((l) => l.split(' ')).filter((p) => p.length === 2 && /^\d+$/.test(p[1])).map(([k, v]) => [k, Number(v)]));
}
function makeAdmin(dbName) {
  const password = crypto.randomBytes(18).toString('base64url');
  execFileSync(ENGINE, ['bootstrap'], { cwd: OUT, stdio: 'ignore', env: { PATH: '/usr/bin:/bin', NODE_ENV: 'test', DATABASE_URL: `postgres://sellright@127.0.0.1:55432/${dbName}`,
    BOOTSTRAP_STORE_SLUG: 'phase0-shop', ADMIN_EMAIL: 'perf@phase0.invalid', ADMIN_PASSWORD: password, STOREFRONT_URL: 'http://localhost:4300' } });
  return password;
}
async function signIn(password) {
  const r = await call('POST', '/v1/admin/login', { headers: shopper(), body: { email: 'perf@phase0.invalid', password, returnToken: true } });
  if (!r.json?.token) throw new Error(`admin sign-in failed: ${r.status} ${JSON.stringify(r.json)}`);
  admin = { authorization: `Bearer ${r.json.token}`, 'x-store-slug': 'phase0-shop' };
}
function loadData(dbName) {
  const list = (sql) => db('q', dbName, sql).split('\n').filter(Boolean);
  data = { slugs: list('SELECT slug FROM product ORDER BY slug'), skus: list('SELECT v.sku FROM product_variant v JOIN stock s ON s.variant_id = v.id WHERE s.on_hand > 1000 ORDER BY v.sku'),
    open: list(`SELECT code FROM "order" o WHERE state = 'Paid' AND EXISTS (SELECT 1 FROM order_line l WHERE l.order_id = o.id AND l.fulfilled_qty = 0) ORDER BY code`) };
}
let tracking = 0;
const importBody = (n) => ({ rows: data.open.splice(0, n).map((code) => ({ code, tracking: `9400${String(++tracking).padStart(18, '0')}` })), source: 'csv' });
async function importRows(rec, step, n) {
  const body = importBody(n);
  const r = await call('POST', '/v1/admin/import-tracking', { headers: admin, body }).then(timed(rec, step));
  return { rows: body.rows.length, updated: r.json?.updated, emailsQueued: r.json?.emailsQueued, ms: Math.round(r.ms), status: r.status };
}

// What a request costs when it finds no open database connection, as after a quiet spell. The pool's health check is
// sped up so that a short gap is enough; the warm series keeps the defaults. Requests are 1.5 s apart.
async function connectionProbe() {
  const out = {};
  const url = `postgres://sellright_app@127.0.0.1:55432/${BASE}`;
  for (const [name, extra] of [['reused', {}], ['new_connection', { DATABASE_URL: `${url}?pool_health_check_period=200ms`, PGPOOL_IDLE_TIMEOUT_MS: '500' }]]) {
    await startEngine(BASE, extra);
    const rec = new Recorder();
    for (let i = 0; i < 32; i++) {
      await sleep(1500);
      const product = await call('GET', `/v1/shop/catalog/products/${pick(data.slugs)}`, { headers: shopper() });
      await sleep(1500 * (name === 'reused' ? 0 : 1));
      const list = await call('GET', '/v1/shop/catalog/products?limit=24', { headers: shopper() });
      if (i >= 2) { rec.add('product', product, product.ms); rec.add('shop_list', list, list.ms); }
    }
    await stopEngine();
    out[name] = rec.summary();
    log('connection probe', name, JSON.stringify(Object.fromEntries(Object.entries(out[name]).map(([k, v]) => [k, [v.p50, v.p95]]))));
  }
  return out;
}

// Plans of the statements the engine really sends, from auto_explain in the server log.
async function explain(dbName, label, password, imports) {
  db('autoexplain', dbName, 1);
  await startEngine(dbName);
  samples = []; mine.clear();
  startSampling(dbName);
  await signIn(password);
  await sleep(1000);
  const reads = ['shop_list', 'collection', 'product', 'search', 'search_facet', 'stock', 'cart', 'admin_list', 'admin_tab', 'admin_counts', 'admin_search'];
  const rec = new Recorder();
  for (let i = 0; i < 2; i++) for (const j of reads) await J[j](rec, i);
  const offset = fs.statSync(PG_LOG).size;
  const clean = new Recorder();
  for (const j of reads) await J[j](clean, 0); // warm: these are the plans kept
  let imported = null;
  if (imports) imported = await importRows(clean, 'import_5', 5);
  await sleep(1000);
  const fd = fs.openSync(PG_LOG, 'r');
  const size = fs.fstatSync(fd).size;
  const buf = Buffer.alloc(size - offset);
  fs.readSync(fd, buf, 0, buf.length, offset);
  fs.closeSync(fd);
  const pids = new Set([...mine.keys(), ...db('pids', dbName).split('\n').map(Number)]);
  const entries = buf.toString().split(/\n(?=\d{4}-\d\d-\d\d )/).filter((e) => { const m = e.match(/^\S+ \S+ \S+ \[(\d+)\]/); return m && pids.has(Number(m[1])) && e.includes('duration:'); });
  fs.writeFileSync(path.join(OUT, `explain-${label}.txt`), entries.join('\n'));
  // and the cost of each read with nothing else running
  const alone = new Recorder();
  for (let i = 0; i < 30; i++) for (const j of reads) await J[j](alone, i);
  stopSampling();
  await stopEngine();
  log(`explain ${label}: ${entries.length} plans`);
  return { plans: entries.length, imported, sequential30: alone.summary() };
}

const results = { at: new Date().toISOString(), cpu: CPU, engine: ENGINE, fake: { providerMs: PROVIDER_MS, smtpMs: SMTP_MS }, windows: [] };
const save = () => fs.writeFileSync(path.join(OUT, 'results.json'), JSON.stringify(results, null, 1));
let durability = [];
let cleaning = false;
async function cleanup() {
  if (cleaning) return;
  cleaning = true;
  try { stopSampling(); await stopEngine(); } catch (e) { console.error(e.message); }
  if (durability.length) db('durability-off', BASE, ...durability);
  for (const d of [BASE, SCALE]) db('drop', d);
  results.after = db('settings', BASE);
  save();
  stripe.close(); smtp.close();
  log('cleaned up; durability settings restored:', durability.join(',') || 'nothing changed');
}
for (const sig of ['SIGINT', 'SIGTERM', 'SIGHUP']) process.on(sig, () => cleanup().then(() => process.exit(1)));

try {
  await new Promise((r) => stripe.listen(0, '127.0.0.1', r));
  await new Promise((r) => smtp.listen(0, '127.0.0.1', r));
  if ((await call('GET', '/v1/readyz')).status !== 0) throw new Error(`port ${PORT} is in use`);
  agent.destroy();
  results.counts = prepare(BASE, 1000, 8000, 20000);
  const password = makeAdmin(BASE);
  loadData(BASE);
  durability = db('durability-on', BASE).split('\n').filter(Boolean);
  await sleep(1000);
  results.settings = db('settings', BASE);

  const cold = [];
  for (let i = 0; i < 7; i++) {
    const ready = await startEngine(BASE);
    const first = await call('GET', '/v1/shop/catalog/products?limit=24', { headers: shopper() });
    const second = await call('GET', '/v1/shop/catalog/products?limit=24', { headers: shopper() });
    cold.push({ readyMs: +ready.toFixed(1), firstListMs: +first.ms.toFixed(1), secondListMs: +second.ms.toFixed(1), status: first.status });
    await stopEngine();
  }
  results.coldStart = cold;
  log('cold start', JSON.stringify(cold.map((c) => [c.readyMs, c.firstListMs])));

  await startEngine(BASE);
  startSampling(BASE);
  await signIn(password);
  await sleep(20_000 * F);
  results.windows.push(await window_('idle_60s', BASE, () => sleep(60_000 * F))); // no readiness polling: it would be load
  for (const j of Object.keys(J)) { const warm = new Recorder(); for (let i = 0; i < 3; i++) await J[j](warm, i); }
  for (const [j, rate, seconds] of ISOLATED) {
    results.windows.push(await measured(`iso_${j}@${rate}/s`, BASE, (rec) => openLoop(rate, seconds * F, (i, due) => J[j](rec, i, due))));
    save();
  }
  results.imports = [];
  for (const n of [100, 500, 1000]) {
    results.windows.push(await measured(`import_${n}_alone`, BASE, async (rec) => { results.imports.push(await importRows(rec, `import_${n}`, n)); }));
    save();
  }
  results.windows.push(await measured('drain_after_imports_45s', BASE, () => sleep(45_000 * F)));
  const mix = (rec, seconds) => Promise.all(MIX.map(([j, rate]) => openLoop(rate, seconds, (i, due) => J[j](rec, i, due))));
  results.windows.push(await measured('mix_quiet_60s', BASE, (rec) => mix(rec, 60 * F)));
  const fixture = async (rec) => {
    const load = mix(rec, 60 * F);
    for (let k = 0; k < 2; k++) { await sleep((k ? 25_000 : 5_000) * F); results.imports.push({ duringMix: true, ...(await importRows(rec, 'import_300', 300)) }); }
    await load;
  };
  results.windows.push(await measured('mix_with_import_email_60s', BASE, fixture));
  save();
  stopSampling();
  await stopEngine();
  results.ordersPlaced = db('q', BASE, `SELECT state, count(*) FROM "order" WHERE code NOT LIKE 'PERF-%' GROUP BY state ORDER BY state`);
  results.outboxAtEnd = db('q', BASE, "SELECT status, count(*), coalesce(extract(epoch from now() - min(created_at))::int, 0) FROM email_outbox GROUP BY status ORDER BY status");
  results.connectionProbe = await connectionProbe();
  save();

  results.explainBase = await explain(BASE, 'base', password, true);
  results.scaleCounts = prepare(SCALE, 5000, 30000, 100000);
  const password2 = makeAdmin(SCALE);
  loadData(SCALE);
  results.explainScale = await explain(SCALE, 'scale', password2, true);
} finally {
  await cleanup();
}
process.exit(0);
