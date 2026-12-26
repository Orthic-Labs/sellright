// What the load generators of run.mjs and vm/measure.mjs share: stand-ins for the providers, the HTTP client, the
// recorder, a fixed-arrival-rate loop and the journeys.
import http from 'node:http';
import net from 'node:net';
import crypto from 'node:crypto';

export const sleep = (ms) => new Promise((r) => setTimeout(r, ms));
export const rnd = (n) => Math.floor(Math.random() * n);
export const pick = (a) => a[rnd(a.length)];
export const log = (...m) => console.log(new Date().toISOString().slice(11, 19), ...m);
let ipSeq = 0;
// Each shopper request names its own address: the engine trusts x-real-ip from its proxy, which the generator stands for.
const nextIP = () => { ipSeq++; return `10.${(ipSeq >> 16) & 255}.${(ipSeq >> 8) & 255}.${ipSeq & 255}`; };
export const shopper = () => ({ 'x-real-ip': nextIP() });
// What the journeys draw from: { slugs, skus, open } of the seeded data, and the admin's request headers.
export const state = { data: null, admin: null, port: 0 };

// ── stand-ins ──
const intents = new Map();
export const fakeCalls = { stripe: 0, smtp: 0 };
export const PROVIDER_MS = 150; // fixed answer time of the fake Stripe
export const SMTP_MS = 100; // fixed time the fake relay takes to accept a message
export const stripe = http.createServer((req, res) => {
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
export const smtp = net.createServer((s) => {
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
export const agent = new http.Agent({ keepAlive: true, maxSockets: 128 });
export function call(method, url, { headers = {}, body } = {}) {
  const started = performance.now();
  return new Promise((resolve) => {
    const data = body === undefined ? null : JSON.stringify(body);
    const r = http.request({ host: '127.0.0.1', port: state.port, method, path: url, agent,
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
export class Recorder {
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
export async function openLoop(rate, seconds, fn) {
  const n = Math.round(rate * seconds), t0 = performance.now() + 20, all = [];
  for (let i = 0; i < n; i++) {
    const due = t0 + (i * 1000) / rate;
    const wait = due - performance.now();
    if (wait > 0) await sleep(wait);
    all.push(fn(i, due));
  }
  await Promise.all(all);
}
export const timed = (rec, step, due) => (res) => { rec.add(step, res, due === undefined ? res.ms : performance.now() - due); return res; };

// ── journeys ──
const get = (rec, step, url, due, headers = shopper()) => call('GET', url, { headers }).then(timed(rec, step, due));
const NOUNS = ['jacket', 'shirt', 'hoodie', 'trouser', 'cap', 'beanie', 'glove', 'scarf', 'vest', 'parka', 'sock', 'belt'];
const address = (i) => ({ fullName: `Perf Buyer ${i}`, line1: `${i} Synthetic Way`, city: 'Testville', province: 'CA', postalCode: '90000', country: 'US', phone: '5550100' });
export const J = {
  shop_list: (rec, i, due) => get(rec, 'shop_list', `/v1/shop/catalog/products?limit=24&offset=${i % 10 < 7 ? 0 : 24 * rnd(Math.min(40, Math.ceil((state.data?.slugs.length ?? 960) / 24)))}`, due),
  shop_page_40: (rec, i, due) => get(rec, 'shop_list_offset_936', '/v1/shop/catalog/products?limit=24&offset=936', due), // vm/measure.mjs, size deep
  shop_last_page: (rec, i, due) => get(rec, 'shop_list_offset_4968', '/v1/shop/catalog/products?limit=24&offset=4968', due),
  collection: (rec, i, due) => get(rec, 'collection_facet', `/v1/shop/catalog/products?limit=24&collectionSlug=perf-c${1 + rnd(12)}`, due),
  product: (rec, i, due) => get(rec, 'product', `/v1/shop/catalog/products/${pick(state.data.slugs)}`, due),
  search: (rec, i, due) => get(rec, 'search', `/v1/shop/catalog/search?term=${pick(NOUNS)}&take=24`, due),
  search_facet: (rec, i, due) => get(rec, 'search_instock_facet', `/v1/shop/catalog/search?term=${pick(NOUNS)}&take=24&inStock=true&collectionSlug=perf-c${1 + rnd(12)}`, due),
  stock: (rec, i, due) => get(rec, 'stock', `/v1/shop/catalog/products/${pick(state.data.slugs)}/stock`, due),
  async cart(rec, i, due) {
    const headers = shopper();
    const items = [{ sku: pick(state.data.skus), quantity: 1 }, { sku: pick(state.data.skus), quantity: 2 }];
    await call('POST', '/v1/shop/cart/estimate', { headers, body: { items, shippingMethodCode: 'e2e-flat', shipCountry: 'US' } }).then(timed(rec, 'quote_estimate', due));
    const made = await call('POST', '/v1/shop/cart', { headers, body: { items } }).then(timed(rec, 'cart_create'));
    const token = made.status < 300 ? made.json?.token ?? made.json?.cart?.token : null;
    if (token) await get(rec, 'cart_quote_read', `/v1/shop/cart/${token}?includeShippingMethods=1&shipCountry=US`, undefined, headers);
  },
  async order(rec, i, due) {
    const headers = shopper();
    const n = ipSeq; // this shopper's number
    const placed = await call('POST', '/v1/shop/checkout', { headers: { ...headers, 'idempotency-key': crypto.randomUUID() },
      body: { items: [{ sku: pick(state.data.skus), quantity: 1 }, { sku: pick(state.data.skus), quantity: 1 }], email: `buyer${n}@perf.invalid`, shippingMethodCode: 'e2e-flat', shippingAddress: address(n) },
    }).then(timed(rec, 'checkout', due));
    const { code, receiptToken } = placed.json ?? {};
    if (placed.status !== 200 || !receiptToken) return;
    const own = { ...headers, 'x-receipt-token': receiptToken };
    const intent = await call('POST', `/v1/shop/orders/${code}/payment-intent`, { headers: own }).then(timed(rec, 'payment_intent(fake)'));
    if (!intent.json?.intentId) return;
    await call('POST', `/v1/shop/orders/${code}/pay`, { headers: own, body: { method: 'stripe', token: intent.json.intentId } }).then(timed(rec, 'pay_verify(fake)'));
  },
  admin_list: (rec, i, due) => get(rec, 'admin_orders', `/v1/admin/orders?page=${1 + (i % 3)}`, due, state.admin),
  // vm/measure.mjs, size worst: 100,000 orders at 25 a page, 10,000 of them cancelled
  admin_page_100: (rec, i, due) => get(rec, 'admin_orders_page_100', '/v1/admin/orders?page=100', due, state.admin),
  admin_last_page: (rec, i, due) => get(rec, 'admin_orders_page_4000', '/v1/admin/orders?page=4000', due, state.admin),
  admin_cancelled: (rec, i, due) => get(rec, 'admin_orders_tab_cancelled', '/v1/admin/orders?tab=cancelled', due, state.admin),
  admin_cancelled_deep: (rec, i, due) => get(rec, 'admin_orders_tab_cancelled_page_400', '/v1/admin/orders?tab=cancelled&page=400', due, state.admin),
  admin_tab: (rec, i, due) => get(rec, 'admin_orders_tab_tofulfil', '/v1/admin/orders?tab=tofulfil', due, state.admin),
  admin_counts: (rec, i, due) => get(rec, 'admin_tab_counts', '/v1/admin/orders/tab-counts', due, state.admin),
  admin_search: (rec, i, due) => get(rec, 'admin_orders_search', `/v1/admin/orders?q=shopper${1 + rnd(8000)}%40`, due, state.admin),
};
// The admin is bootstrapped with this address.
export const ADMIN_EMAIL = 'perf@phase0.invalid';
export async function signIn(password) {
  const r = await call('POST', '/v1/admin/login', { headers: shopper(), body: { email: ADMIN_EMAIL, password, returnToken: true } });
  if (!r.json?.token) throw new Error(`admin sign-in failed: ${r.status} ${JSON.stringify(r.json)}`);
  state.admin = { authorization: `Bearer ${r.json.token}`, 'x-store-slug': 'phase0-shop' };
}
