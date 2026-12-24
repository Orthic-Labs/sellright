#!/usr/bin/env node
// Full-request latency of two engine builds in the VM boot.sh started (1 vCPU, 2 GiB, engine and PostgreSQL inside). The
// load generator and the provider stand-ins run here, outside it. The builds alternate (before after before after), each
// run on a fresh copy of the same data, at fixed arrival rates.
//
//   node scripts/perf/vm/measure.mjs --work <boot.sh work directory> --size small|base|scale|deep|checkout|worst --out <dir> [--smoke 0.1]
import { execFileSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import path from 'node:path';
import { sleep, log, state, stripe, smtp, agent, call, Recorder, openLoop, J, shopper, signIn } from '../lib.mjs';

const args = Object.fromEntries(process.argv.slice(2).join(' ').split('--').filter(Boolean).map((a) => a.trim().split(/\s+/)));
const WORK = path.resolve(args.work), OUT = path.resolve(args.out), F = Number(args.smoke ?? 1);
state.port = 18080;
fs.mkdirSync(OUT, { recursive: true });

const ssh = (command) => execFileSync('ssh', ['-i', path.join(WORK, 'key'), '-p', '2222', '-o', 'StrictHostKeyChecking=no', '-o', 'UserKnownHostsFile=/dev/null',
  '-o', 'LogLevel=ERROR', '-o', 'ControlMaster=auto', '-o', `ControlPath=${WORK}/ssh.sock`, '-o', 'ControlPersist=600', 'perf@127.0.0.1', command],
{ encoding: 'utf8', maxBuffer: 64 << 20, stdio: ['ignore', 'pipe', 'inherit'] }).trim();
const guest = (command, env = '') => ssh(`${env} perf/repo/scripts/perf/vm/guest.sh ${command}`);

// size: products, customers, orders (and 1 for the worst-case data of seed.sql); arrivals per second of each journey alone; samples of each per run; the mix
const SIZES = {
  // a small store; three runs a build, as differences of a millisecond need more than two to tell from noise
  small: { data: [100, 200, 300], alone: { shop_list: 8, collection: 6, search: 4, admin_list: 2 }, samples: 300, mixSeconds: 180,
    arms: ['before', 'after', 'after', 'before', 'before', 'after'],
    mix: { shop_list: 3, collection: 1, search: 1, admin_list: 1, product: 4, stock: 5, cart: 1, order: 0.5 } },
  // the scale data, mostly sold out and with payments on cancelled orders; deep pages of both lists
  worst: { data: [5000, 30000, 100000, 1], samples: 100, mixSeconds: 150,
    alone: { shop_list: 4, shop_page_40: 2, shop_last_page: 1, collection: 4, search: 2, admin_list: 1, admin_page_100: 1, admin_last_page: 0.5, admin_cancelled: 1, admin_cancelled_deep: 0.5 },
    mix: { shop_list: 2, collection: 1, search: 1, admin_list: 0.8, admin_cancelled: 0.3, product: 3, stock: 3, cart: 0.5, order: 0.25 } },
  base: { data: [1000, 8000, 20000], alone: { shop_list: 8, collection: 6, search: 4, admin_list: 2 }, samples: 200, mixSeconds: 180,
    mix: { shop_list: 3, collection: 1, search: 1, admin_list: 1, product: 4, stock: 5, cart: 1, order: 0.5 } },
  scale: { data: [5000, 30000, 100000], alone: { shop_list: 5, collection: 4, search: 2.5, admin_list: 1 }, samples: 160, mixSeconds: 200,
    mix: { shop_list: 2, collection: 1, search: 1, admin_list: 0.8, product: 3, stock: 3, cart: 0.5, order: 0.25 } },
  // the scale data, pages far down the shop list: a per-row check runs for every row the offset skips
  deep: { data: [5000, 30000, 100000], alone: { shop_page_40: 2, shop_last_page: 1 }, samples: 160 },
  // the scale mix with four times the orders, and a balanced sequence of builds: enough checkouts to compare their tail
  checkout: { data: [5000, 30000, 100000], alone: {}, samples: 0, mixSeconds: 200, arms: ['before', 'after', 'after', 'before', 'before', 'after'],
    mix: { shop_list: 2, collection: 1, search: 1, admin_list: 0.8, product: 3, stock: 3, cart: 0.5, order: 1 } },
};
const size = SIZES[args.size];
const STEPS = { shop_list: 'shop_list', collection: 'collection_facet', search: 'search', admin_list: 'admin_orders' };
const DEEP = { shop_page_40: 'shop_list_offset_936', shop_last_page: 'shop_list_offset_4968', admin_page_100: 'admin_orders_page_100',
  admin_last_page: 'admin_orders_page_4000', admin_cancelled: 'admin_orders_tab_cancelled', admin_cancelled_deep: 'admin_orders_tab_cancelled_page_400' };

const cpu = (line) => line.trim().split(/\s+/).map(Number).slice(0, 8); // user nice system idle iowait irq softirq steal
const share = (a, b) => { const d = b.map((x, i) => x - a[i]), all = d.reduce((x, y) => x + y, 0); return { busyPct: +(100 * (1 - (d[3] + d[4]) / all)).toFixed(1), stealPct: +(100 * d[7] / all).toFixed(2) }; };
const hostCPU = () => cpu(fs.readFileSync('/proc/stat', 'utf8').split('\n')[0].replace(/^cpu\s+/, ''));
const mark = () => { const [t, , ...f] = guest('mark').split(/\s+/); return { t, cpu: f.map(Number).slice(0, 8), host: hostCPU() }; };

const windows = []; // one per arm run and load
async function measure(arm, run, load, work) {
  const rec = new Recorder(), from = mark();
  await work(rec);
  const to = mark();
  const [minAvailable, swapTotal, swapUsed, engineRss] = guest(`memory ${from.t}`).split(' ').map((x) => Math.round(Number(x) / 1024));
  const steps = Object.fromEntries([...rec.steps].map(([name, s]) => [name, { lat: [...s.lat], errors: s.errors }]));
  windows.push({ arm, run, load, steps, guest: share(from.cpu, to.cpu), host: share(from.host, to.host), memMiB: { minAvailable, swapTotal, swapUsed, engineRss } });
  log(arm, run, load, Object.entries(rec.summary()).map(([k, v]) => `${k} n=${v.ok} p50=${v.p50} p95=${v.p95} max=${v.max}${Object.keys(v.errors).length ? ` errors=${JSON.stringify(v.errors)}` : ''}`).join('; '),
    `| guest busy ${windows.at(-1).guest.busyPct}% steal ${windows.at(-1).guest.stealPct}% avail ${minAvailable} MiB swap ${swapUsed}`);
}

// The answers of a fixed set of reads, to hold one build's against the other's on the same data.
async function answers() {
  const urls = [];
  const offsets = { small: [0, 24, 72], worst: [0, 24, 960, 936, 4968] }[args.size] ?? [0, 24, 960];
  for (const offset of offsets) urls.push(`/v1/shop/catalog/products?limit=24&offset=${offset}`);
  for (let c = 1; c <= 12; c++) urls.push(`/v1/shop/catalog/products?limit=100&collectionSlug=perf-c${c}`);
  for (const term of ['jacket', 'shirt', 'belt']) urls.push(`/v1/shop/catalog/search?term=${term}&take=100`);
  const admin = (args.size === 'small' ? [1, 2, 3] : [1, 2, 3, 50]).map((p) => `/v1/admin/orders?page=${p}&pageSize=100`)
    .concat(['tofulfil', 'refunded', 'cancelled'].map((t) => `/v1/admin/orders?tab=${t}`))
    .concat(args.size === 'worst' ? ['page=100', 'page=4000', 'tab=cancelled&page=400'].map((q) => `/v1/admin/orders?${q}`) : []);
  const out = [];
  for (const [list, headers] of [[urls, shopper()], [admin, state.admin]]) {
    for (const u of list) {
      const r = await call('GET', u, { headers });
      if (r.status !== 200 || !r.json?.items?.length) throw new Error(`${u}: ${r.status}, ${r.json?.items?.length} items`);
      out.push(crypto.createHash('sha256').update(JSON.stringify(r.json)).digest('hex'));
    }
  }
  return out;
}

await new Promise((r) => stripe.listen(4444, '127.0.0.1', r));
await new Promise((r) => smtp.listen(4425, '127.0.0.1', r));
const password = crypto.randomBytes(18).toString('hex');
log(guest(`setup ${size.data.join(' ')}`, `ADMIN_PASSWORD=${password}`).replace(/\n/g, ', '));
const differences = guest('settings');
log('settings, package cluster (<) against the measured one (>):\n' + differences);
state.data = { slugs: guest('data slugs').split('\n'), skus: guest('data skus').split('\n') };

let reference = null, compared = 0;
const runs = { before: 0, after: 0 };
try {
  for (const arm of size.arms ?? ['before', 'after', 'before', 'after']) {
    const run = ++runs[arm];
    guest(`start ${arm}`);
    await signIn(password);
    const got = await answers();
    reference ??= got;
    const differing = got.filter((h, i) => h !== reference[i]).length;
    if (differing) throw new Error(`${arm} run ${run}: ${differing} of ${got.length} answers differ from the first run's`);
    compared = got.length;
    const warm = new Recorder();
    for (let i = 0; i < 20; i++) for (const j of Object.keys(size.mix ?? size.alone)) if (j !== 'order' || i < 3) await J[j](warm, i);
    await sleep(3000);
    for (const [j, rate] of Object.entries(size.alone)) {
      await measure(arm, run, j, (rec) => openLoop(rate, (size.samples * F) / rate, (i, due) => J[j](rec, i, due)));
    }
    if (size.mix) await measure(arm, run, 'mix', (rec) => Promise.all(Object.entries(size.mix).map(([j, rate]) => openLoop(rate, size.mixSeconds * F, (i, due) => J[j](rec, i, due)))));
    guest('stop');
    agent.destroy();
  }
} finally {
  log(guest('end'));
  stripe.close(); smtp.close();
}

const quantile = (l, p) => (l.length ? +l[Math.min(l.length - 1, Math.ceil(p * l.length) - 1)].toFixed(1) : null);
const stats = (load, step, arm) => {
  const of = windows.filter((w) => w.load === load && w.arm === arm);
  const lat = of.flatMap((w) => w.steps[step]?.lat ?? []).sort((a, b) => a - b);
  const errors = of.reduce((n, w) => n + Object.values(w.steps[step]?.errors ?? {}).reduce((a, b) => a + b, 0), 0);
  const perRun = (p) => of.map((w) => quantile([...(w.steps[step]?.lat ?? [])].sort((a, b) => a - b), p));
  return { n: lat.length, p50: quantile(lat, 0.5), p95: quantile(lat, 0.95), max: quantile(lat, 1), errors, runsP95: perRun(0.95), runsMax: perRun(1) };
};
const rows = [...Object.keys(size.alone).map((j) => [j, STEPS[j] ?? DEEP[j]]), ...(size.mix ? [...Object.values(STEPS), ...(size.mix.admin_cancelled ? [DEEP.admin_cancelled] : []), 'product', 'stock', 'checkout'].map((s) => ['mix', s]) : [])];
const table = [`### ${args.size}: ${size.data[0]} products, ${size.data[2]} orders (ms, all runs of a build together)`, '',
  '| Load | Request | n before/after | before p50 / p95 / max | after p50 / p95 / max | errors | p95 per run, before | p95 per run, after | max per run, before | max per run, after |', '|---|---|---|---|---|---|---|---|---|---|',
  ...rows.map(([load, step]) => {
    const a = stats(load, step, 'before'), b = stats(load, step, 'after');
    return `| ${load === 'mix' ? 'mix' : 'alone'} | ${step} | ${a.n}/${b.n} | ${a.p50} / ${a.p95} / ${a.max} | ${b.p50} / ${b.p95} / ${b.max} | ${a.errors}/${b.errors} | ${a.runsP95.join(', ')} | ${b.runsP95.join(', ')} | ${a.runsMax.join(', ')} | ${b.runsMax.join(', ')} |`;
  }), '', '| Run | Load | guest busy % | guest steal % | host steal % | min MemAvailable MiB | swap total / used MiB | engine RSS MiB |', '|---|---|---|---|---|---|---|---|',
  ...windows.map((w) => `| ${w.arm} ${w.run} | ${w.load} | ${w.guest.busyPct} | ${w.guest.stealPct} | ${w.host.stealPct} | ${w.memMiB.minAvailable} | ${w.memMiB.swapTotal} / ${w.memMiB.swapUsed} | ${w.memMiB.engineRss} |`),
  '', `${compared} fixed reads answered identically by both builds.`].join('\n');
console.log(table);
fs.writeFileSync(path.join(OUT, `table-${args.size}.md`), table + '\n');
fs.writeFileSync(path.join(OUT, `results-${args.size}.json`), JSON.stringify({ size, settingsDiff: differences, windows }));
if (process.env.GITHUB_STEP_SUMMARY) fs.appendFileSync(process.env.GITHUB_STEP_SUMMARY, table + '\n');
process.exit(0);
