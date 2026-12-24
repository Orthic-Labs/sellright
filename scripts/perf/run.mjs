#!/usr/bin/env node
// Small-server baseline of the Go engine and PostgreSQL, on loopback with synthetic data only.
//
//   taskset -c 0-2 node scripts/perf/run.mjs --engine <sellright-engine> --out <empty dir outside the repo> [--cpu 3]
//
// It makes its own PostgreSQL cluster (all SQL goes through db.sh) and removes it at the end, and starts its own stand-ins
// for Stripe and SMTP. The engine (`worker`: API and jobs in one process, as the installer runs it) is pinned to --cpu.
// The result is <out>/results.json and <out>/explain-*.txt (candidates.mjs reads those). --smoke 0.1 shortens every
// window, to try the script out. If the run is killed hard, the directory db.sh init printed is removed with
//   PERF_CLUSTER=<directory> scripts/perf/db.sh stop
import { spawn, execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import crypto from 'node:crypto';
import { fileURLToPath } from 'node:url';
import { sleep, pick, log, shopper, state, stripe, smtp, fakeCalls, PROVIDER_MS, SMTP_MS, agent, call, Recorder, openLoop, timed, J, ADMIN_EMAIL, signIn } from './lib.mjs';

const here = path.dirname(fileURLToPath(import.meta.url));
const args = Object.fromEntries(process.argv.slice(2).join(' ').split('--').filter(Boolean).map((a) => a.trim().split(/\s+/)));
if (!args.engine || !args.out) throw new Error('usage: run.mjs --engine <binary> --out <dir> [--cpu 3]');
const ENGINE = path.resolve(args.engine);
const OUT = path.resolve(args.out);
const CPU = String(args.cpu ?? 3);
const PORT = Number(args.port ?? 39901);
const F = Number(args.smoke ?? 1); // --smoke 0.1 shortens every window, to try the script out
const BASE = 'perf_base_test';
const SCALE = 'perf_scale_test';
const DB_SH = path.join(here, 'db.sh');
state.port = PORT;
fs.mkdirSync(OUT, { recursive: true });

const db = (...a) => execFileSync(DB_SH, a.map(String), { encoding: 'utf8', maxBuffer: 64 << 20, stdio: ['ignore', 'pipe', 'pipe'] }).trim();
const CLUSTER = db('init');
process.env.PERF_CLUSTER = CLUSTER; // for every later db.sh
const PGDATA = path.join(CLUSTER, 'data');
const PG_LOG = path.join(CLUSTER, 'server.log');
const url = (role, dbName) => db('url', role, dbName);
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
    DATABASE_URL: url('sellright_app', dbName), STOREFRONT_URL: 'http://localhost:4300', METRICS_ACCESS: 'loopback', RATE_LIMIT_BACKEND: 'postgres',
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
  db('create', dbName);
  const counts = db('seed', dbName, products, 6, customers, orders);
  log(dbName, counts.replace(/\n/g, ', '));
  return Object.fromEntries(counts.split('\n').map((l) => l.split(' ')).filter((p) => p.length === 2 && /^\d+$/.test(p[1])).map(([k, v]) => [k, Number(v)]));
}
function makeAdmin(dbName) {
  const password = crypto.randomBytes(18).toString('base64url');
  execFileSync(ENGINE, ['bootstrap'], { cwd: OUT, stdio: 'ignore', env: { PATH: '/usr/bin:/bin', NODE_ENV: 'test', DATABASE_URL: url('sellright', dbName),
    BOOTSTRAP_STORE_SLUG: 'phase0-shop', ADMIN_EMAIL, ADMIN_PASSWORD: password, STOREFRONT_URL: 'http://localhost:4300' } });
  return password;
}
function loadData(dbName) {
  const list = (sql) => db('q', dbName, sql).split('\n').filter(Boolean);
  state.data = { slugs: list('SELECT slug FROM product ORDER BY slug'), skus: list('SELECT v.sku FROM product_variant v JOIN stock s ON s.variant_id = v.id WHERE s.on_hand > 1000 ORDER BY v.sku'),
    open: list(`SELECT code FROM "order" o WHERE state = 'Paid' AND EXISTS (SELECT 1 FROM order_line l WHERE l.order_id = o.id AND l.fulfilled_qty = 0) ORDER BY code`) };
}
let tracking = 0;
const importBody = (n) => ({ rows: state.data.open.splice(0, n).map((code) => ({ code, tracking: `9400${String(++tracking).padStart(18, '0')}` })), source: 'csv' });
async function importRows(rec, step, n) {
  const body = importBody(n);
  const r = await call('POST', '/v1/admin/import-tracking', { headers: state.admin, body }).then(timed(rec, step));
  return { rows: body.rows.length, updated: r.json?.updated, emailsQueued: r.json?.emailsQueued, ms: Math.round(r.ms), status: r.status };
}

// What a request costs when it finds no open database connection, as after a quiet spell. The pool's health check is
// sped up so that a short gap is enough; the warm series keeps the defaults. Requests are 1.5 s apart.
async function connectionProbe() {
  const out = {};
  const app = url('sellright_app', BASE);
  for (const [name, extra] of [['reused', {}], ['new_connection', { DATABASE_URL: `${app}&pool_health_check_period=200ms`, PGPOOL_IDLE_TIMEOUT_MS: '500' }]]) {
    await startEngine(BASE, extra);
    const rec = new Recorder();
    for (let i = 0; i < 32; i++) {
      await sleep(1500);
      const product = await call('GET', `/v1/shop/catalog/products/${pick(state.data.slugs)}`, { headers: shopper() });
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
  db('autoexplain', 1);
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
  db('autoexplain', -1); // off again before the next seed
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
let cleaning = false;
async function cleanup() {
  if (cleaning) return;
  cleaning = true;
  try { stopSampling(); await stopEngine(); } catch (e) { console.error(e.message); }
  db('stop');
  save();
  stripe.close(); smtp.close();
  log('cleaned up: cluster stopped and removed', CLUSTER);
}
for (const sig of ['SIGINT', 'SIGTERM', 'SIGHUP']) process.on(sig, () => cleanup().then(() => process.exit(1)));

try {
  await new Promise((r) => stripe.listen(0, '127.0.0.1', r));
  await new Promise((r) => smtp.listen(0, '127.0.0.1', r));
  if ((await call('GET', '/v1/readyz')).status !== 0) throw new Error(`port ${PORT} is in use`);
  agent.destroy();
  db('template', ENGINE);
  results.counts = prepare(BASE, 1000, 8000, 20000);
  const password = makeAdmin(BASE);
  loadData(BASE);
  results.settings = db('settings');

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
