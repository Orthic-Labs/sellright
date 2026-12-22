/** Runs the real job passes against scripted receivers. One JSON line per scenario: how to seed the database, what the
 *  receivers answer, what the pass sent, and every row it left. internal/jobs replays it. FUZZ_SEED, FUZZ_N (60), FUZZ_OUT;
 *  DATABASE_URL must be the serving role, OWNER_DATABASE_URL the owner: as a superuser one store's pass sees all stores' rows. */
import http2 from 'node:http2';
import net from 'node:net';
import { generateKeyPairSync } from 'node:crypto';
import { appendFileSync, writeFileSync } from 'node:fs';
import { afterAll, it, vi } from 'vitest';
import pg from 'pg';

type Answer = { status: number; body?: string; error?: string };
type Sent = { url: string; method: string; headers: Record<string, string>; body: string };
type Smtp = Partial<Record<'greeting' | 'ehlo' | 'helo' | 'auth' | 'mail' | 'rcpt' | 'data' | 'end', string>>; // '' hangs up
const wire = vi.hoisted(() => ({ answers: {} as Record<string, unknown[]>, sent: [] as unknown[], push: '' }));
const answerFor = (url: string): Answer => { const k = Object.keys(wire.answers).find((x) => url.includes(x)); const list = (k ? wire.answers[k] : undefined) as Answer[] | undefined; return (list && (list.length > 1 ? list.shift() : list[0])) ?? { status: 200, body: '{}' }; };
const record = (url: string, init: any): Answer => { wire.sent.push({ url, method: init.method ?? 'GET', headers: Object.fromEntries(Object.entries(init.headers ?? {}).map(([k, v]) => [k.toLowerCase(), String(v)])), body: String(init.body ?? '') }); return answerFor(url); };
vi.mock('../src/security/outbound-url.js', async (real) => ({ ...(await real() as object), safeOutboundFetch: async (url: string, init: any = {}) => {
  const a = record(url, init); if (a.error) throw new Error(a.error); return new Response(a.status === 204 ? null : a.body ?? '{}', { status: a.status }); } }));
vi.mock('node:http2', async (real) => { const m = await real() as typeof http2; return { ...m, default: m, connect: () => m.connect(wire.push) }; });
vi.mock('../src/manifest/stock-hook.js', () => ({ onStockChanged: (slug: string) => { wire.sent.push({ url: 'stock:' + slug, method: '', headers: {}, body: '' }); } }));
vi.mock('../src/payments/stripe-reconcile.js', async (real) => { const none = async () => ({ checked: 0, settled: 0, held: 0, cancelled: 0, errors: 0, flagged: 0, bound: 0, found: 0 });
  return { ...(await real() as object), sweepStaleStripeIntents: none, sweepStaleBalanceIntents: none, sweepOrphanPreMints: none, discoverStaleUntrackedIntents: none, stripeDiscoverable: async (_: string, c: any) => c?.discover === true }; });

const { env } = await import('../src/env.js');
const { closePools } = await import('../src/db/client.js');
const jobs = {
  emails: (await import('../src/email/outbox.js')).deliverEmails, webhooks: (await import('../src/webhooks/emit.js')).deliverWebhooks, push: (await import('../src/push/outbox.js')).deliverPushes,
  lists: (await import('../src/jobs/listmonk-sync.js')), ads: (await import('../src/ads/openai-capi.js')), stale: (await import('../src/jobs/release-stale-allocations.js')).releaseStaleAllocations,
  trash: (await import('../src/jobs/trash-abandoned-orders.js')).trashAbandonedOrders, purge: (await import('../src/jobs/purge-cancelled-orders.js')).purgeCancelledOrders, carts: (await import('../src/jobs/cart-maintenance.js')),
  holds: (await import('../src/jobs/reservation-release-sweep.js')), stuck: (await import('../src/jobs/webhook-reaper.js')).reapStuckWebhooks, events: (await import('../src/jobs/processed-event-reaper.js')).reapProcessedEvents,
  sessions: (await import('../src/jobs/session-reaper.js')).reapSessions, outboxes: (await import('../src/jobs/outbox-retention.js')).reapOutboxes, steps: (await import('../src/jobs/passkey-prune.js')).prunePasskeyChallenges,
};
(await import('../src/payments/policy/default-policy.js')).installDefaultPaymentPolicy?.();
const owner = new pg.Client(process.env.OWNER_DATABASE_URL); await owner.connect();

let state = Number(process.env.FUZZ_SEED ?? 1) >>> 0;
const rnd = (n: number) => { state = (Math.imul(state, 1664525) + 1013904223) >>> 0; return Math.floor((state / 2 ** 32) * n); };
const pick = <T>(xs: readonly T[]): T => xs[rnd(xs.length)]!;
const q = (v: unknown): string => (v === null || v === undefined ? 'NULL' : typeof v === 'number' || typeof v === 'boolean' ? String(v) : v instanceof At ? v.sql : Array.isArray(v) ? `ARRAY[${v.map(q).join(',')}]::text[]`
  : `'${(typeof v === 'object' ? JSON.stringify(v) : String(v)).replaceAll("'", "''")}'`);
class At { constructor(readonly sql: string) {} }
/** A time relative to now, in minutes. */
const ago = (m: number) => new At(`now() - interval '${m} minutes'`);
const ins = (t: string, row: Record<string, unknown>) => `INSERT INTO "${t}" (${Object.keys(row).join(', ')}) VALUES (${Object.values(row).map(q).join(', ')})`;
let serial = 0;
const id = (n = ++serial) => `00000000-0000-4000-8000-${String(n).padStart(12, '0')}`;
const A = 'aaaaaaaa-0000-4000-8000-000000000001', B = 'bbbbbbbb-0000-4000-8000-000000000001';
const seedStores = (a: object = {}, b: object = {}) => [ins('store', { id: A, slug: 'shop-a', name: 'Shop A', currency: 'USD', config: a }), ins('store', { id: B, slug: 'shop-b', name: 'Shop B', currency: 'USD', config: b })];

/** Rows with their clock columns as minutes from now, so that both engines see the same at different times. */
const dumpOf: Record<string, [columns: string, clocks: string[]]> = {
  email_outbox: ['id, store_id, status, attempts, last_error', ['next_attempt_at', 'sent_at', 'claimed_at', 'first_failed_at', 'updated_at']], push_outbox: ['id, status, attempts, last_error', ['next_attempt_at', 'sent_at', 'claimed_at', 'first_failed_at', 'updated_at']],
  webhook_delivery: ["CASE WHEN topic IN ('email.dead', 'cart.abandoned') THEN NULL ELSE id END AS id, topic, payload, status, attempts, last_error", ['next_attempt_at', 'delivered_at', 'claimed_at', 'first_failed_at', 'updated_at']],
  audit_log: ['store_id, actor, entity, entity_id, action, from_state, to_state, data', ['at']], admin_device_token: ['token', []], subscriber: ['id, status', ['listmonk_synced_at', 'updated_at']],
  order: ['id, state, metadata', ['deleted_at', 'updated_at']], order_line: ['id, cancelled_qty', []], stock: ['variant_id, allocated, on_hand', []], cart: ['id, status, revision', ['updated_at']], cart_line: ['id', []],
  order_reservation: ['id, state, release_reason', ['released_at', 'release_requested_at']], session: ['id', []], processed_event: ['id', []], admin_auth_challenge: ['token_hash', []], admin_passkey_challenge: ['challenge_hash', []], customer_passkey_challenge: ['challenge_hash', []],
};
const dump = (tables: string[]) => tables.map((t) => { const [cols, clocks] = dumpOf[t]!; const list = [cols, ...clocks.map((c) => `floor((extract(epoch FROM ${c} - now()) + 30) / 60)::int AS ${c}`)].join(', ');
  return `SELECT coalesce(jsonb_agg(to_jsonb(x) ORDER BY to_jsonb(x)::text), '[]'::jsonb)::text FROM (SELECT ${list} FROM "${t}") x`; });

/** A mail server that says what it is told to say, session by session. */
const mail = { script: [] as Smtp[], seen: [] as unknown[] };
const smtp = net.createServer((c) => {
  const s = (mail.script.length > 1 ? mail.script.shift() : mail.script[0]) ?? {}, got = { commands: [] as string[], data: '' }; mail.seen.push(got);
  const say = (k: keyof Smtp, def: string) => { const v = s[k] ?? def; if (v === '') c.destroy(); else c.write(v.split('\n').join('\r\n') + '\r\n'); return v; };
  let buf = '', body = false; c.on('error', () => undefined); say('greeting', '220 mail.example ESMTP');
  c.on('data', (d) => { buf += d.toString('latin1'); for (;;) {
    if (body) { const i = buf.indexOf('\r\n.\r\n'); if (i < 0) return; got.data = Buffer.from(buf.slice(0, i + 2), 'latin1').toString('base64'); buf = buf.slice(i + 5); body = false; say('end', '250 2.0.0 queued'); continue; }
    const i = buf.indexOf('\r\n'); if (i < 0) return; const line = buf.slice(0, i); buf = buf.slice(i + 2); got.commands.push(Buffer.from(line, 'latin1').toString('utf8').replace(/^EHLO .*/, 'EHLO').replace(/^HELO .*/, 'HELO'));
    if (/^EHLO/.test(line)) say('ehlo', '250-mail.example\n250-SMTPUTF8\n250-8BITMIME\n250 AUTH PLAIN LOGIN'); else if (/^HELO/.test(line)) say('helo', '250 ok');
    else if (/^AUTH PLAIN/.test(line)) say('auth', '235 2.7.0 ok'); else if (/^AUTH LOGIN/.test(line)) c.write('334 VXNlcm5hbWU6\r\n');
    else if (/^MAIL/.test(line)) say('mail', '250 ok'); else if (/^RCPT/.test(line)) say('rcpt', '250 ok'); else if (/^DATA/.test(line)) { if (/^[23]/.test(say('data', '354 go'))) body = true; }
    else if (got.commands.at(-2) === 'AUTH LOGIN') c.write('334 UGFzc3dvcmQ6\r\n'); else say('auth', '235 ok'); } });
});
const apns = http2.createServer((req, res) => { let b = ''; req.on('data', (d) => { b += d; }); req.on('end', () => {
  const h = req.headers; const a = record(`https://apns${req.url}`, { method: h[':method'], body: b, headers: { 'apns-topic': h['apns-topic'], 'apns-push-type': h['apns-push-type'], 'content-type': h['content-type'], authorization: String(h.authorization).split('.').length === 3 ? 'jwt' : 'bad' } });
  res.writeHead(a.status, { 'content-type': 'application/json' }); res.end(a.body ?? ''); }); });
await new Promise<void>((ok) => smtp.listen(0, '127.0.0.1', ok)); await new Promise<void>((ok) => apns.listen(0, '127.0.0.1', ok));
wire.push = `http://127.0.0.1:${(apns.address() as net.AddressInfo).port}`;
const p8 = generateKeyPairSync('ec', { namedCurve: 'P-256' }).privateKey.export({ type: 'pkcs8', format: 'pem' }) as string;

interface Scenario { name: string; job: string; opts?: Record<string, unknown>; env?: Record<string, unknown>; seed: string[]; answers?: Record<string, Answer[]>; smtp?: Smtp[]; tables: string[] }
const list: Scenario[] = [];
const add = (s: Scenario) => list.push(s);

// ── e-mail
const letter = (o: Record<string, unknown> = {}, payload: object = {}) => ins('email_outbox', { id: id(), store_id: A, kind: 'order_confirmation', recipient: 'buyer@example.com', payload: { to: 'buyer@example.com', from: 'Shop A <orders@shop-a.example>', subject: 'Größe — order', html: '<p>Hi &amp; bye</p>', text: 'Hi & bye', ...payload }, next_attempt_at: ago(5), updated_at: ago(5), ...o });
const deadHook = ins('webhook_endpoint', { id: id(9001), store_id: A, url: 'https://hook.example/x', topics: ['*'], secret: 's3cret' });
const mailTables = ['email_outbox', 'webhook_delivery', 'audit_log'];
const SMTP: Array<[string, Smtp[]]> = [['accepted', [{}]], ['busy', [{ greeting: '421 4.3.2 try later' }]], ['no welcome', [{ greeting: '554 go away' }]], ['hangs up', [{ greeting: '' }]], ['only HELO', [{ ehlo: '502 what', helo: '250 hi' }]], ['no HELO either', [{ ehlo: '502 what', helo: '502 no' }]],
  ['wrong password', [{ auth: '535 5.7.8 bad credentials' }]], ['LOGIN only', [{ ehlo: '250-x\n250 AUTH LOGIN' }]], ['LOGIN refused', [{ ehlo: '250-x\n250 AUTH LOGIN', auth: '535 no' }]], ['sender refused', [{ mail: '550 5.1.0 no' }]], ['greylisted', [{ rcpt: '451 4.7.1 greylisted' }]], ['unknown recipient', [{ rcpt: '550 5.1.1 nobody' }]],
  ['no data', [{ data: '554 no' }]], ['refused at the end', [{ end: '552 5.3.4 too big' }]], ['deferred at the end', [{ end: '451-4.3.0 later\n451 please' }]], ['hangs up at the end', [{ end: '' }]], ['hangs up in the middle', [{ rcpt: '' }]], ['no extensions', [{ ehlo: '250 x' }]]];
for (const [name, smtp] of SMTP) for (const attempts of [0, 4]) add({ name: `mail ${name}, ${attempts} tries before`, job: 'emails', seed: [...seedStores(), deadHook, letter({ attempts, ...(attempts ? { last_error: 'before', first_failed_at: ago(90) } : {}) })], smtp, tables: mailTables });
add({ name: 'mail states', job: 'emails', seed: [...seedStores(), letter({ next_attempt_at: ago(-5) }), letter({ status: 'sent' }), letter({ status: 'dead' }), letter({ status: 'processing', attempts: 1 }), letter({ status: 'processing', attempts: 1, updated_at: ago(11) }), letter({ status: 'processing', attempts: 5, updated_at: ago(11) }), letter({ store_id: B })], smtp: [{}], tables: mailTables });
add({ name: 'mail senders', job: 'emails', seed: [...seedStores(), letter({}, { from: undefined }), letter({}, { from: 'orders@default.example.com' }), letter({}, { from: 'x@bad.example' }), letter({}, { from: 'X <x@sub.bad.example>' }), letter({}, { replyTo: 'Kim <kim@example.com>' }), letter({}, { canary: true, marker: 'health.canary' }), letter({}, { to: 'jõ@example.com' })], smtp: [{}], tables: mailTables });
add({ name: 'mail limit', job: 'emails', opts: { limit: 3 }, seed: [...seedStores(), ...[9, 8, 7, 6, 5].map((m) => letter({ next_attempt_at: ago(m) }))], smtp: [{}], tables: mailTables });
add({ name: 'mail off', job: 'emails', env: { SMTP_ENABLED: 'false' }, seed: [...seedStores(), letter()], tables: mailTables });
add({ name: 'mail without a relay', job: 'emails', env: { SMTP_HOST: undefined, SMTP_USER: undefined }, seed: [...seedStores(), letter()], tables: mailTables });

// ── webhooks
const hook = (n: number, o: Record<string, unknown> = {}) => ins('webhook_endpoint', { id: id(9000 + n), store_id: A, url: `https://hook${n}.example/in?x=1`, topics: ['*'], secret: 'sécret' + n, ...o });
const event = (n: number, o: Record<string, unknown> = {}) => ins('webhook_delivery', { id: id(), store_id: A, endpoint_id: id(9000 + n), topic: 'order.paid', payload: { z: 1, a: [1.50, null, 'é', 1e21], 10: 'n', '2': 'm', nested: { b: '<&>', a: ' ' } }, next_attempt_at: ago(5), updated_at: ago(5), ...o });
const hookTables = ['webhook_delivery'];
for (const [name, a] of [['taken', { status: 204 }], ['taken, 299', { status: 299 }], ['refused', { status: 500, body: 'no' }], ['moved', { status: 200, error: 'Outbound redirects are not allowed' }], ['private', { status: 0, error: 'Outbound URL must not resolve to private network addresses' }], ['gone', { status: 410 }]] as Array<[string, Answer]>)
  for (const attempts of [0, 2, 5]) add({ name: `hook ${name}, ${attempts} tries before`, job: 'webhooks', seed: [...seedStores(), hook(1), event(1, { attempts, ...(attempts ? { first_failed_at: ago(60), last_error: 'x' } : {}) })], answers: { hook1: [a.status === 204 ? { status: 204, body: undefined } : a] }, tables: hookTables });
add({ name: 'hook states', job: 'webhooks', seed: [...seedStores(), hook(1), hook(2, { enabled: false }), hook(3, { store_id: B }), event(1, { status: 'processing' }), event(1, { status: 'delivered' }), event(1, { status: 'failed' }), event(1, { next_attempt_at: ago(-3) }), event(2), event(3, { store_id: B }), event(1, { topic: 'health.canary', payload: { canary: true } })], tables: hookTables });
add({ name: 'hook limit', job: 'webhooks', opts: { limit: 2 }, seed: [...seedStores(), hook(1), event(1, { next_attempt_at: ago(9) }), event(1, { next_attempt_at: ago(8) }), event(1, { next_attempt_at: ago(7) })], tables: hookTables });

// ── push
const staff = (live = true) => [ins('admin_user', { id: id(8001), email: 'staff@example.com' }), ins('admin_user_store', { admin_user_id: id(8001), store_id: A, role: 'owner' }), ins('session', { id: id(8002), admin_user_id: id(8001), token_hash: 't', expires_at: ago(live ? -600 : 1), created_at: ago(30) })];
const device = (token: string, o: Record<string, unknown> = {}) => ins('admin_device_token', { store_id: A, admin_user_id: id(8001), token, kind: 'apns', environment: 'production', topics: ['*'], session_id: id(8002), ...o });
const note = (o: Record<string, unknown> = {}) => ins('push_outbox', { id: id(), store_id: A, topic: 'order.paid', device_token: 'dev1', environment: 'production', payload: { aps: { alert: { title: 'New order', body: 'A — $1' } }, 7: 1 }, next_attempt_at: ago(5), updated_at: ago(5), ...o });
const pushTables = ['push_outbox', 'admin_device_token'];
for (const [name, a] of [['taken', { status: 200, body: '' }], ['gone', { status: 410, body: '{"reason":"Unregistered"}' }], ['bad token', { status: 400, body: '{"reason":"BadDeviceToken"}' }], ['bad topic', { status: 400, body: '{"reason":"BadTopic"}' }], ['busy', { status: 503, body: 'oops' }]] as Array<[string, Answer]>)
  for (const attempts of [0, 4]) add({ name: `push ${name}, ${attempts} tries before`, job: 'push', seed: [...seedStores(), ...staff(), device('dev1'), device('dev2'), note({ attempts })], answers: { dev1: [a] }, tables: pushTables });
add({ name: 'push to those signed in', job: 'push', seed: [...seedStores(), ...staff(false), device('dev1'), note(), note({ topic: 'health.canary', device_token: 'canary' }), note({ device_token: 'nobody' })], tables: pushTables });
add({ name: 'push live activity', job: 'push', seed: [...seedStores(), ...staff(), device('dev1', { kind: 'live_activity' }), note({ topic: 'order.paid#live' }), note({ status: 'processing', updated_at: ago(12), attempts: 1 }), note({ status: 'processing' }), note({ environment: 'sandbox' })], tables: pushTables });
add({ name: 'push without a key', job: 'push', env: { APNS_KEY_ID: undefined }, seed: [...seedStores(), ...staff(), device('dev1'), note()], tables: pushTables });

// ── mailing list
const listServer = { listmonk: { url: 'https://lists.example/', apiUser: 'api', apiToken: 'tok', listId: 3 } };
const person = (email: string, o: Record<string, unknown> = {}) => ins('subscriber', { id: id(), store_id: A, email, kind: 'newsletter', topic: '', status: 'confirmed', created_at: ago(1000 - ++serial), updated_at: ago(500), ...o });
const remote = (email: string, o: object = {}, membership: object | null = { id: 3, subscription_status: 'confirmed' }) => ({ id: 12, email, status: 'enabled', lists: [{ id: 9, subscription_status: 'confirmed' }, ...(membership ? [membership] : [])], ...o });
const j = (data: unknown, status = 200): Answer => ({ status, body: JSON.stringify({ data }) });
const E = "o'neil\\x@example.com";
const LIST: Array<[string, Record<string, Answer[]>]> = [
  ['new', { 'api/subscribers': [j(remote(E))] }], ['new, other case', { 'api/subscribers': [j(remote(E.toUpperCase()))] }], ['new, not on the list', { 'api/subscribers': [j(remote(E, {}, null))] }], ['somebody else', { 'api/subscribers': [j(remote('x@y.example'))] }], ['blocked', { 'api/subscribers': [j(remote(E, { status: 'blocklisted' }))] }],
  ['odd status', { 'api/subscribers': [j(remote(E, { status: 'zombie' }))] }], ['odd membership', { 'api/subscribers': [j(remote(E, {}, { id: 3, subscription_status: 'maybe' }))] }], ['server down', { 'api/subscribers': [{ status: 502 }] }], ['no lists', { 'api/subscribers': [j({ id: 1, email: E, status: 'enabled' })] }],
  ['known, on the list', { '?query=': [j({ results: [remote(E)] })], 'api/subscribers': [{ status: 409 }] }], ['known, opted out', { '?query=': [j({ results: [remote(E, {}, { id: 3, subscription_status: 'unsubscribed' })] })], 'api/subscribers': [{ status: 409 }] }],
  ['known, added', { '?query=': [j({ results: [remote(E, {}, null)] })], 'query/lists': [j(true)], 'subscribers/12': [j(remote(E))], 'api/subscribers': [{ status: 409 }] }], ['known, not added', { '?query=': [j({ results: [remote(E, {}, null)] })], 'query/lists': [j(true)], 'subscribers/12': [j(remote(E, {}, null))], 'api/subscribers': [{ status: 409 }] }],
  ['known, add fails', { '?query=': [j({ results: [remote(E, {}, null)] })], 'query/lists': [{ status: 500 }], 'api/subscribers': [{ status: 409 }] }], ['known, not found', { '?query=': [j({ results: [] })], 'api/subscribers': [{ status: 409 }] }], ['known, search fails', { '?query=': [{ status: 400 }], 'api/subscribers': [{ status: 409 }] }],
  ['known, read back somebody else', { '?query=': [j({ results: [remote(E, {}, null)] })], 'query/lists': [j(true)], 'subscribers/12': [j(remote(E, { id: 13 }))], 'api/subscribers': [{ status: 409 }] }]];
for (const [name, answers] of LIST) add({ name: `list: ${name}`, job: 'lists', seed: [...seedStores(listServer), person(E, { name: pick([null, 'Pat', '']) })], answers, tables: ['subscriber'] });
add({ name: 'list: who is told', job: 'lists', opts: { limit: 2 }, seed: [...seedStores(listServer, { listmonk: { ...listServer.listmonk, listId: 0 } }), person('a@x.example', { kind: 'waitlist' }), person('b@x.example', { status: 'pending' }), person('c@x.example', { listmonk_synced_at: ago(9) }), person('d@x.example', { kind: 'order' }), person('e@x.example'), person('f@x.example'), person('g@x.example', { store_id: B })], answers: { 'api/subscribers': [j(remote('d@x.example')), j(remote('e@x.example', {}, { id: 3, subscription_status: 'unconfirmed' }))] }, tables: ['subscriber'] });

// ── orders
const goods = [ins('product', { id: id(7001), store_id: A, slug: 'p', name: 'P', status: 'active' }), ...[1, 2].map((n) => ins('product_variant', { id: id(7001 + n), store_id: A, product_id: id(7001), sku: 'V' + n, name: 'V' + n, price: 1000 })), ...[1, 2].map((n) => ins('stock', { variant_id: id(7001 + n), store_id: A, on_hand: 10, allocated: 6 }))];
let codes = 1000;
const orderOf = (o: Record<string, unknown> = {}, lines: Array<Record<string, unknown>> = [{}]) => { const oid = (o.id as string) ?? id(); return { id: oid, sql: [ins('order', { id: oid, store_id: A, code: String(++codes), state: 'PendingPayment', currency: 'USD', subtotal: 1000, grand_total: 1000, created_at: ago(200), updated_at: ago(200), ...o }),
  ...lines.map((l) => ins('order_line', { id: id(), store_id: A, order_id: oid, variant_id: id(7002), quantity: 2, unit_price: 500, line_subtotal: 1000, line_total: 1000, variant_sku: 'V1', variant_name: 'V1', ...l }))] }; };
const attempt = (order: string, o: Record<string, unknown> = {}) => ins('payment_attempt', { id: id(), store_id: A, order_id: order, operation: 'charge', method: 'nmi', account_id: 'x', mode: 'live', amount: 1000, currency: 'USD', idempotency_key: id(), fingerprint: 'f', status: 'failed', ...o });
const cancelledRow = (order: string, minutes: number, data: object = { cancelSource: 'release-stale' }) => ins('audit_log', { store_id: A, actor: 'x', entity: 'order', entity_id: order, action: 'cancel', from_state: 'PendingPayment', to_state: 'Cancelled', data, at: ago(minutes) });
const orderTables = ['order', 'order_line', 'stock', 'audit_log', 'order_reservation'];
const pend = [orderOf(), orderOf({ created_at: ago(10) }), orderOf({ state: 'Paid' }), orderOf({}, [{ variant_id: id(7002), quantity: 3, cancelled_qty: 1 }, { variant_id: id(7003), quantity: 1 }, { variant_id: null }]), orderOf(), orderOf(), orderOf(), orderOf({ metadata: { vendure: { financialReconciliationV1: null } } }), orderOf({ metadata: { stripeDiscovery: { hold: true } } }), orderOf({ metadata: { stripeDiscovery: { checkedAt: 'x' } } }), orderOf()];
const pending = (config: object) => [...seedStores(config), ...goods, ...pend.flatMap((o) => o.sql), attempt(pend[4]!.id, { status: 'processing' }), attempt(pend[5]!.id, { status: 'failed' }), attempt(pend[6]!.id, { operation: 'intent', method: 'stripe', status: 'failed' }), attempt(pend[10]!.id, { operation: 'intent', method: 'stripe', status: 'cancelled' }),
  ins('payment', { store_id: A, order_id: pend[5]!.id, amount: 1000, method: 'nmi', state: 'Authorized' }), ins('order_reservation', { id: id(6001), store_id: A, order_id: pend[0]!.id, kind: 'k', owner_key: 'o', state: 'held' })];
for (const apply of [true, false]) for (const discover of [true, false]) add({ name: `stale orders, apply ${apply}, discovery ${discover}`, job: 'stale', opts: { apply, ttlMin: 60 }, seed: pending({ discover }), tables: orderTables });
const gone = Array.from({ length: 14 }, (_, i) => orderOf({ state: i === 1 ? 'PendingPayment' : 'Cancelled', ...(i === 2 ? { deleted_at: ago(5) } : {}), ...(i === 3 ? { metadata: { retainCancelled: true } } : {}), ...(i === 4 ? { metadata: { vendure: { financialReconciliationV1: {} } } } : {}) }));
const cancelled = [...seedStores(), ...goods, ...gone.flatMap((o) => o.sql), ...gone.map((o, i) => cancelledRow(o.id, i === 5 ? 20 : i === 13 ? 2000 : 100, i === 6 ? {} : undefined)), cancelledRow(gone[7]!.id, 90, { by: 'staff' }), cancelledRow(gone[8]!.id, 5000, { by: 'staff' }), attempt(gone[9]!.id, { status: 'unknown' }), attempt(gone[0]!.id, { status: 'cancelled' }),
  ins('payment', { store_id: A, order_id: gone[10]!.id, amount: 1, method: 'nmi', state: 'Settled' }), ins('payment', { store_id: A, order_id: gone[0]!.id, amount: 1, method: 'nmi', state: 'Declined' }), ins('audit_log', { store_id: A, actor: 'x', entity: 'order', entity_id: gone[11]!.id, action: 'pay', to_state: 'Paid', at: ago(3000) }), ins('fulfillment', { store_id: A, order_id: gone[12]!.id, state: 'Pending' })];
for (const apply of [true, false]) add({ name: `trash, apply ${apply}`, job: 'trash', opts: { apply, minutes: 60 }, seed: cancelled, tables: ['order', 'audit_log'] });
add({ name: 'purge counted', job: 'purge', opts: { apply: false, hours: 1.5 }, seed: cancelled, tables: ['order', 'audit_log'] });
const held = [orderOf({ state: 'Cancelled' }), orderOf({ state: 'Cancelled' }), orderOf({ state: 'Refunded' }), orderOf({ state: 'Paid' }), orderOf({ state: 'Cancelled', metadata: { vendure: { financialReconciliationV1: {} } } }), orderOf({ state: 'Cancelled' })];
const payRow = (n: number, order: string) => ins('payment', { id: id(n), store_id: A, order_id: order, amount: 1000, method: 'nmi', state: 'Settled' });
const used = (n: number) => ({ state: 'consumed', consumed_at: ago(90), provider_terminal_at: ago(90), consumed_payment_id: id(n), consumed_operation_id: 'op' + n });
const hold = (n: number, order: string, o: Record<string, unknown>) => ins('order_reservation', { id: id(n), store_id: A, order_id: order, kind: 'k', owner_key: 'o' + n, state: 'held', release_requested_at: ago(50), release_reason: 'order_cancelled', ...o });
for (const discover of [true, false]) add({ name: `reservations, discovery ${discover}`, job: 'holds', seed: [...seedStores({ discover }), ...goods, ...held.flatMap((o) => o.sql), hold(6101, held[0]!.id, {}), hold(6102, held[1]!.id, {}), attempt(held[1]!.id, { status: 'processing' }), payRow(6201, held[2]!.id), payRow(6202, held[3]!.id), hold(6103, held[2]!.id, { ...used(6201), release_on_full_refund: true }), hold(6104, held[2]!.id, { ...used(6201), release_on_full_refund: false }), hold(6105, held[3]!.id, { ...used(6202), release_on_full_refund: true }), hold(6106, held[4]!.id, {}), hold(6107, held[5]!.id, { release_requested_at: null })], tables: ['order_reservation', 'audit_log'] });

// ── carts
const cart = (o: Record<string, unknown> = {}, lines = 1) => { const c = id(); return [ins('cart', { id: c, store_id: A, token: 'tok' + c.slice(-4), status: 'active', email: pick([null, 'c@example.com']), created_at: ago(9000), updated_at: ago(3000), expires_at: ago(-100), ...o }), ...Array.from({ length: lines }, (_, n) => ins('cart_line', { id: id(), store_id: A, cart_id: c, sku: 'V' + n, quantity: 1 }))]; };
const conv = orderOf({ state: 'Paid' });
for (const config of [{}, { cart: { abandonAfterHours: 100, ttlDays: 1, retentionDays: 30 } }, { cart: { abandonAfterHours: 0, retentionDays: 0.5 } }]) add({ name: `carts ${JSON.stringify(config)}`, job: 'carts', seed: [...seedStores(config), hook(1), ...goods, ...conv.sql, ...cart(), ...cart({ updated_at: ago(30) }), ...cart({}, 0), ...cart({ expires_at: ago(5) }, 0), ...cart({ status: 'merged', expires_at: ago(5) }, 0), ...cart({ status: 'merged' }, 0), ...cart({ expires_at: ago(5) }), ...cart({ status: 'abandoned' }), ...cart({ status: 'abandoned', updated_at: ago(800) }, 2), ...cart({ status: 'converted', converted_order_id: conv.id, expires_at: ago(5) }, 0), ...cart({ status: 'abandoned', converted_order_id: conv.id })], tables: ['cart', 'cart_line', 'webhook_delivery'] });

// ── retention
const day = 1440;
const ended = [...seedStores(), ...staff(), ...[[8, null], [6, null], [-1, null], [-9, 1], [-9, -1]].map(([d, legacy]) => ins('session', { id: id(), admin_user_id: id(8001), token_hash: id(), expires_at: ago(d! * day), legacy_expires_at: legacy === null ? null : ago(legacy! * 60) }))];
for (const apply of [true, false]) { add({ name: `sessions, apply ${apply}`, job: 'sessions', opts: { apply }, seed: ended, tables: ['session'] });
  add({ name: `provider events, apply ${apply}`, job: 'events', opts: { apply, retentionDays: 30 }, seed: [...seedStores(), 'DELETE FROM processed_event', ...[31, 29, 400].map((d) => ins('processed_event', { id: 'e' + d, type: 't', processed_at: ago(d * day) }))], tables: ['processed_event'] });
  add({ name: `outboxes, apply ${apply}`, job: 'outboxes', opts: { apply }, seed: [...seedStores(), hook(1), ...['sent', 'dead', 'pending', 'processing'].flatMap((status) => [31, 91, 5].flatMap((d) => [letter({ status, updated_at: ago(d * day), sent_at: status === 'sent' && d === 31 ? ago(5) : null }), note({ status, updated_at: ago(d * day) })])), ...['delivered', 'failed', 'pending'].flatMap((status) => [31, 91].map((d) => event(1, { status, updated_at: ago(d * day) })))], tables: ['email_outbox', 'push_outbox', 'webhook_delivery'] });
  add({ name: `stuck deliveries, apply ${apply}`, job: 'stuck', opts: { apply, graceMin: 10 }, seed: [...seedStores(), hook(1), event(1, { status: 'processing', updated_at: ago(11), attempts: 2, claimed_at: ago(11) }), event(1, { status: 'processing', updated_at: ago(9) }), event(1, { status: 'processing', updated_at: ago(30), last_error: 'HTTP 500' })], tables: hookTables }); }
const step = (t: string, m: number, o: object) => ins(t, { challenge_hash: t + m, kind: 'login', rp_id: 'x', nonce_hash: 'n', expires_at: ago(m), ...o });
add({ name: 'sign-in steps', job: 'steps', seed: [...seedStores(), ...staff(), 'DELETE FROM admin_auth_challenge', 'DELETE FROM admin_passkey_challenge', ...[59, 61, -5].flatMap((m) => [step('admin_passkey_challenge', m, {}), step('customer_passkey_challenge', m, { store_id: A }), ins('admin_auth_challenge', { token_hash: 't' + m, kind: 'password_reset', credential_digest: 'd', admin_user_id: id(8001), epoch: 1, expires_at: ago(m) })])], tables: ['admin_auth_challenge', 'admin_passkey_challenge', 'customer_passkey_challenge'] });

// ── advertising
const T = ['Ada', 'Mary-Jane', "O'Neil", 'José', '  ', '', '李 小龙', 'von  der Heide', null];
const address = () => pick([null, {}, { fullName: pick(['Ada Lovelace King', 'Cher', '', ' José  Núñez ']), phone: pick(['+1 (415) 555-2671', '4155552671', '020 7946 0018', 'none', '123', null, '0049 30 123456']), country: pick(['US', 'GB', 'de', '', null, 'USA']), province: pick(['CA', ' ', 'x'.repeat(200)]), city: pick(['San José', null]), postalCode: pick(['94103', ' SW1A 1AA ']) }]);
const paid = (o: Record<string, unknown> = {}, meta: object = {}) => orderOf({ state: 'Paid', placed_at: ago(60 + serial), metadata: meta, ...o }, Array.from({ length: rnd(4) }, () => ({ ...((n) => ({ quantity: 1 + rnd(5), edit_removed_qty: n, cancelled_qty: n }))(rnd(2)), line_total: rnd(9999), product_name: pick([null, '', 'Tee "x"']), variant_sku: pick(['', 'S-1']), variant_name: pick(['', 'Red']) })));
const money = (order: string, mode = 'live') => attempt(order, { status: 'settled', mode });
const ADS: Array<[string, Answer]> = [['accepted', { status: 200 }], ['refused', { status: 400, body: 'bad   event for a@b.example, Bearer abc.def' }], ['busy', { status: 429, body: 'slow' }], ['down', { status: 503, body: 'x'.repeat(900) }]];
for (const [name, a] of ADS) for (const live of [true, false]) { const o = paid({}, { adMatch: { ip: '1.2.3.4', userAgent: 'UA', obref: 'r', visitorId: ' v ' }, contact: { email: ' Kim@Example.com ' }, attribution: { oppref: 'p' } }); add({ name: `ads ${name}, live ${live}`, job: 'ads', opts: { validateOnly: !live }, seed: [...seedStores(), ...goods, ...o.sql, money(o.id)], answers: { openai: [a] }, tables: ['order'] }); }
{ const s = (x: object) => ({ openaiCapi: { at: 'x', tries: 1, ...x } }), iso = (m: number) => new Date(Date.UTC(m < 0 ? 2020 : 2090, 0, 1)).toISOString();
  const os = [paid(), paid({ state: 'PendingPayment' }), paid({ placed_at: ago(8 * day) }), paid({}, s({ status: 'sent' })), paid({}, s({ status: 'validated' })), paid({}, s({ status: 'retry', nextAt: iso(-1), tries: 7 })), paid({}, s({ status: 'retry', nextAt: iso(1) })), paid({ is_demo: true }), paid({ deleted_at: ago(3) }), paid(), paid(), paid({ state: 'Refunded' })];
  for (const live of [true, false]) add({ name: `ads, who is reported, live ${live}`, job: 'ads', opts: { validateOnly: !live }, seed: [...seedStores(), ...goods, ...os.flatMap((o) => o.sql), ...os.map((o, i) => money(o.id, i === 9 ? 'test' : 'live')), money(os[10]!.id, 'test')], answers: { openai: [{ status: 500, body: '' }] }, tables: ['order'] }); }
for (let i = 0; i < Number(process.env.FUZZ_N ?? 20); i++) { const c = id(), o = paid({ customer_id: rnd(3) ? c : null, shipping_address: address(), billing_address: address(), grand_total: rnd(100000), currency: pick(['USD', 'EUR']) }, pick([{}, { contact: { email: pick(['A@B.example', 'nope', '']) } }, { adMatch: { visitorId: pick(['v1', '']) } }]));
  add({ name: `ads event ${i}`, job: 'ads', opts: { validateOnly: false }, seed: [...seedStores(), ...goods, ins('customer', { id: c, store_id: A, email: `c${i}@example.com`, first_name: pick(T), last_name: pick(T), phone: pick([null, '+44 20 7946 0018', '415-555-2671']) }), ...o.sql, money(o.id)], tables: ['order'] }); }

const run: Record<string, (o: any) => Promise<unknown>> = {
  emails: (o) => jobs.emails(o), webhooks: (o) => jobs.webhooks(o), push: () => jobs.push({}), lists: (o) => { jobs.lists.resetListmonkRetryBackoff(); return jobs.lists.listmonkSync(o); }, stale: (o) => jobs.stale(o), trash: (o) => jobs.trash(o), purge: (o) => jobs.purge(o),
  holds: () => { jobs.holds.resetReservationSweepCursor(); return jobs.holds.reservationReleaseSweep(); }, carts: async () => ({ ...(await jobs.carts.abandonStaleCarts(env.CART_ABANDON_HOURS)), ...(await jobs.carts.cleanupExpiredCarts()) }), stuck: (o) => jobs.stuck(o), events: (o) => jobs.events(o), sessions: (o) => jobs.sessions(o),
  outboxes: async (o) => ({ deleted: Object.values((await jobs.outboxes(o)).deleted).reduce((a, b) => a + b, 0) }), steps: async () => { await jobs.steps(); return {}; },
  ads: (o) => jobs.ads.openaiCapiPass({ config: { pixelId: 'px 1', key: 'k', validateOnly: o.validateOnly, storefrontUrl: 'https://default.example.com' }, fetchImpl: async (url, init) => { const a = record(url, init); return new Response(a.body ?? '{}', { status: a.status }); } }),
};
const base = { SMTP_FROM: 'orders@default.example.com', SMTP_HOST: '127.0.0.1', SMTP_PORT: (smtp.address() as net.AddressInfo).port, SMTP_USER: 'relay', SMTP_PASS: 'pässword', FORBIDDEN_SENDER_DOMAINS: 'bad.example', APNS_KEY_P8: p8, APNS_KEY_ID: 'KID', APNS_TEAM_ID: 'TEAM', APNS_BUNDLE_ID: 'com.example.app' };

it('jobs', async () => {
  writeFileSync(process.env.FUZZ_OUT!, '');
  const wrong: string[] = [];
  for (const s of list) {
    if (process.env.ONLY && !s.name.includes(process.env.ONLY)) continue;
    await owner.query('TRUNCATE store CASCADE'); await owner.query("DELETE FROM admin_user WHERE id::text LIKE '00000000-0000-4000-8000-%'");
    let broken = ''; for (const sql of s.seed) await owner.query(sql).catch((e) => { broken = `${s.name}: ${e.message}\n${sql}`; });
    if (broken) { wrong.push(broken); continue; }
    Object.assign(env, base, s.env ?? {});
    wire.answers = structuredClone(s.answers ?? {}); wire.sent = []; mail.script = structuredClone(s.smtp ?? [{}]); mail.seen = [];
    const at = Date.now(), result = await run[s.job]!(s.opts ?? {});
    const rows = []; const sql = dump(s.tables); for (const x of sql) rows.push(JSON.parse((await owner.query(x)).rows[0].coalesce));
    appendFileSync(process.env.FUZZ_OUT!, JSON.stringify({ ...s, tables: undefined, env: s.env ? Object.keys(s.env) : undefined, dump: sql, at, result, sent: wire.sent, mails: mail.seen, rows }) + '\n');
  }
  if (wrong.length) throw new Error(wrong.join('\n'));
  console.log(list.length);
});
afterAll(async () => { smtp.close(); apns.close(); await owner.end(); await closePools(); });
