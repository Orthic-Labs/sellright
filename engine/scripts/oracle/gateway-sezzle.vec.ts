/** Differential corpus for the Go Sezzle client (internal/gateway/sezzle): the real TypeScript client against a scripted
 *  loopback provider, and its pure functions over random input. Synthetic keys only; nothing leaves loopback.
 *  FUZZ_OUT is a file. The checked-in testdata was made with FUZZ_SEED=20261222 FUZZ_N=40; ENGINE_GATEWAY_CORPUS points
 *  the Go test at a directory with a larger sezzle.jsonl. */
import { afterAll, beforeAll, it, vi } from 'vitest';
import { writeFileSync } from 'node:fs';
import { createHmac } from 'node:crypto';
import { provider, rng, utf8, type Reply } from './gateway-lib.js';

vi.hoisted(() => { process.env.NODE_ENV = 'test'; process.env.DATABASE_URL ??= 'postgres://nobody@127.0.0.1:1/none_test'; });
import { createSezzleProvider, normalizeSezzleEvent, sezzleObservedStatus, verifySezzleSignature } from '../src/payments/sezzle.js';
import { prepareSezzleSession } from '../src/payments/session-input.js';
import { decideSezzleRecovery } from '../src/jobs/gateway-recovery.js';

const { int, pick, chance } = rng(Number(process.env.FUZZ_SEED ?? 1));
const N = Number(process.env.FUZZ_N ?? 400);
const rows: string[] = []; const counts: Record<string, number> = {};
const put = (kind: string, row: object) => { counts[kind] = (counts[kind] ?? 0) + 1; rows.push(JSON.stringify({ kind, ...row })); };
let p: Awaited<ReturnType<typeof provider>>;
const realTimeout = AbortSignal.timeout.bind(AbortSignal);
beforeAll(async () => { p = await provider(); AbortSignal.timeout = () => realTimeout(250); });
afterAll(() => p.close());
const transport = ((url: string, init: RequestInit) => { const u = new URL(url); return fetch(`${p.base}/${u.host}${u.pathname}`, init); }) as unknown as typeof fetch;
const sezzle = createSezzleProvider(transport);

const STORE = '11111111-1111-4111-8111-111111111111', ATT = 'a1b2c3d4-0000-4000-8000-00000000000f';
const account = (o: object = {}) => ({ accountId: 'sz-1', storeId: STORE, method: 'sezzle' as const, mode: 'test' as const, publicKey: 'sz_pub_synthetic', privateKey: 'sz_pr_"synthetic"<é>', ...o });
const ACCOUNTS = [account(), account({ mode: 'live' })];
const J = (v: unknown) => utf8(JSON.stringify(v));
const AUTH: Reply = { body: J({ token: 'token-1', expiration_date: '2030-01-01T00:00:00Z' }) };
const FAULTS: Reply[] = [{ fault: 'drop' }, { fault: 'stall' }, { fault: 'partial', body: '{"uu' }, { fault: 'stallbody', body: '{"uu' }, { status: 500, body: 'x' }, { status: 401, body: '{}' }, { status: 422, body: '[{"code":"invalid"}]' }, { status: 302, headers: { location: 'https://elsewhere.example' } },
  { status: 204 }, { body: '' }, { body: '<html>' }, { body: 'null' }, { body: '{}' }, { body: '[]' }, { body: '5' }, { body: '{"uuid":""}' }, { body: J({ uuid: 'x' }), pad: [' ', 1_048_577] }];
const flat = (r: any) => ({ state: r.state, providerRef: r.providerRef ?? null, errorMessage: r.errorMessage ?? null, metadata: r.metadata === undefined ? null : JSON.stringify(r.metadata), ...(r.observedStatus ? { observed: r.observedStatus } : {}) });
async function record(kind: string, input: unknown, replies: Reply[], f: () => Promise<unknown>) {
  const r = await p.run(replies, f);
  put(kind, { in: input, replies, requests: r.requests, out: r.value ?? null, error: r.error === undefined ? null : / JSON|properties of null/.test(r.error) ? 'unreadable' : r.error });
}

const FAR = '2090-01-01T00:00:00Z', PAST = '2020-01-01T00:00:00Z';
const money = (amount_in_cents: unknown, currency: unknown = 'USD') => ({ amount_in_cents, currency });
const event = (cents: unknown, uuid: unknown = 'e-' + int(1, 4), currency: unknown = 'USD') => ({ uuid, amount: money(cents, currency) });
const ORDER = (o: object = {}, a: object | null = {}) => ({ uuid: 'ord-1', reference_id: ATT, order_amount: money(1234), checkout_status: 'completed', intent: 'CAPTURE',
  ...(a ? { authorization: { approved: true, expiration: FAR, captures: [], refunds: [], releases: [], ...a } } : {}), ...o });
const list = (f: () => unknown) => pick([undefined, [], [], [f()], [f()], [f(), f()], null]);
const cap = () => event(pick([1234, 1234, 1234, 1000, 234, 0, -5, '1234', null, 12.5, 1234.0]), pick(['c-1', 'c-1', 'c-2', '', undefined]), pick(['USD', 'USD', 'USD', 'USD', 'usd', undefined]));
const randomOrder = () => {
  const o: any = ORDER({ uuid: pick(['ord-1', 'ord-1', 'ord-1', 'ord-1', 'ord-1', 'ord-2', undefined]), reference_id: pick([ATT, ATT, ATT, ATT, ATT, 'other', undefined]), order_amount: pick([money(1234), money(1234), money(1234), money(1234), money(1234), money(1233), money('1234'), money(1234, 'EUR'), undefined, null]),
    checkout_status: pick(['completed', 'completed', 'denied', 'deleted', undefined, null, 'new_status']), dispute: pick([undefined, undefined, undefined, undefined, null, {}, { id: 0 }, { id: 7, status: 'open' }, { id: '' }]) },
  pick([{}, {}, {}, null]) && { approved: pick([true, true, true, false, undefined, null]), expiration: pick([FAR, FAR, FAR, PAST, undefined, null, '', 'soon', '2020-01-01', '2020-01-01T10:00:00.123+05:30']), captures: list(cap), refunds: chance(0.75) ? undefined : list(cap), releases: chance(0.8) ? undefined : list(cap) });
  if (chance(0.05)) o.authorization = null;
  // An unreadable ledger is told from a wrong order only when the order is the right one: Go reads the whole answer at once.
  if (chance(0.06)) Object.assign(o, ORDER(), { authorization: { approved: true, captures: pick([[null], {}]) } });
  return o;
};

it('calls', async () => {
  const V = (o: object = {}) => ({ storeId: STORE, orderCode: 'SR-1', attemptId: ATT, amount: 1234, currency: 'USD', gateway: ACCOUNTS[0], token: 'ord-1', ...o });
  const verify = (i: any, replies: Reply[]) => record('verify', i, replies, async () => flat(await sezzle.createPayment(i)));
  const refund = (i: any, replies: Reply[]) => record('refund', i, replies, async () => flat(await sezzle.refundPayment!(i)));
  const R = (o: object = {}) => ({ gateway: ACCOUNTS[0], storeId: STORE, providerRef: 'ord-1', amount: 500, currency: 'USD', idempotencyKey: 'refund-1', ...o });
  const act = async (gateway: any, replies: Reply[], ref = 'ord-1') => {
    for (const what of ['captureOrder', 'releaseOrder'] as const) await record(what, { gateway, ref, amount: 1234, currency: 'USD', requestId: ATT + ':x' }, replies, async () => { await sezzle[what](gateway, ref, money(1234) as any, ATT + ':x'); return true; });
  };
  const good: Reply = { body: J(ORDER({}, { captures: [event(1234, 'c-1')] })) };
  for (const gateway of ACCOUNTS) for (const r of [good, ...FAULTS]) {
    await verify(V({ gateway }), [AUTH, r]); await refund(R({ gateway }), [AUTH, r]); await act(gateway, [AUTH, r]);
  }
  for (const r of FAULTS) { await verify(V(), [r, good]); await refund(R(), [r, { body: '{"uuid":"re-1"}' }]); await act(ACCOUNTS[0], [r, { body: '{"uuid":"c-1"}' }]); }
  await refund(R(), [AUTH, { body: '{"uuid":"re-1"}' }]); await act(ACCOUNTS[0], [AUTH, { body: '{"uuid":"c-1"}' }], "a/b?c#d é!~*'()%2F");
  for (const o of [{ token: undefined }, { token: null }, { token: '' }, { token: 5 }, { token: { a: 1 } }, { token: "x y/é" }, { amount: 0 }, { amount: -1 }, { currency: 'EUR' }, { storeId: 'other' }, { attemptId: '' }, { gateway: undefined }, { gateway: account({ method: 'nmi' }) }, { gateway: account({ privateKey: undefined }) }, { gateway: account({ publicKey: '' }) }])
    await verify(V(o), [AUTH, good]);
  for (const o of [{ amount: 0 }, { currency: 'EUR' }, { providerRef: null }, { providerRef: '' }, { idempotencyKey: undefined }, { idempotencyKey: '' }, { storeId: 'other' }, { gateway: account({ privateKey: undefined }) }, { providerRef: 'a b/c', idempotencyKey: 'x:y z' }])
    await refund(R(o), [AUTH, { body: '{"uuid":"re-1"}' }]);
  for (let i = 0; i < N * 8; i++) await verify(V({ gateway: pick(ACCOUNTS) }), [AUTH, { body: J(randomOrder()) }]);
}, 600_000);

it('sessions', async () => {
  const A = { fullName: 'Ann "B" <c>', line1: '1 Road', line2: null, city: 'Zürich', province: 'CA', postalCode: '90001', country: 'US', phone: '1' };
  const L = (o: object = {}) => ({ variantName: 'Blue', productName: 'Shirt', variantSku: 'SKU-1', quantity: 2, unitPrice: 2500, ...o });
  const base = () => {
    const lines = Array.from({ length: int(0, 3) }, (_, i) => L({ variantSku: 'S' + i, quantity: pick([0, 1, 2, 3]), unitPrice: int(0, 4000), productName: pick([null, 'Shirt', undefined, '']), variantName: pick(['Blue', 'Shirt - Blue', 'Shirt']) }));
    const adjustments = chance(0.4) ? Array.from({ length: int(1, 3) }, (_, i) => ({ label: 'Edit ' + i, amount: int(-900, 900) })) : undefined;
    const subtotal = lines.reduce((n, l: any) => n + l.quantity * l.unitPrice, 0), discountTotal = pick([0, 0, int(0, 500)]), shippingTotal = pick([0, 500]), tax = pick([0, 0, int(0, 300)]);
    const grandTotal = subtotal - discountTotal + shippingTotal + tax + (adjustments ?? []).reduce((n, a) => n + a.amount, 0);
    const balance = chance(0.4);
    return { order: { code: pick(['SR-1001', 'SR 1/é?#%', "a!~*'()b"]), receiptToken: 'rt-token', currency: 'USD', grandTotal, subtotal: subtotal + pick([0, 0, 0, 0, 0, 0, 1]), discountTotal, shippingTotal, taxTotal: tax + pick([0, 0, 5, -1]), metadata: pick([{ contact: { email: 'buyer@example.com' } }, { contact: { email: 'buyer@example.com' } }, null, {}, { contact: { email: '' } }]),
      shippingAddress: pick([A, null, { streetLine1: 'S1', streetLine2: 'S2', countryCode: 'GB' }]), billingAddress: pick([null, null, A, {}]) },
      lines, account: pick(ACCOUNTS), amount: balance && grandTotal > 1 ? int(1, grandTotal) : grandTotal, attemptId: ATT, customer: pick([undefined, { email: 'c@example.com', firstName: 'Ann', lastName: null }]), storefrontUrl: 'https://shop.example.com', balance, adjustments } as any;
  };
  const session = { order: { uuid: 'ord-1', checkout_url: 'https://sandbox.checkout.sezzle.com/?id=abc&x=1' } };
  const run = async (i: any, reply: Reply = { body: J(i.account.mode === 'live' ? { order: { ...session.order, checkout_url: 'https://checkout.sezzle.com/?id=abc' } } : session) }) => record('session', i, [AUTH, reply], async () => {
    const input = prepareSezzleSession(i);
    return sezzle.createSession(input).catch((e: Error) => { throw e.message === 'Invalid URL' ? new Error('Untrusted Sezzle checkout URL') : e; }); // nobody sees which
  });
  const fixed = () => ({ order: { code: 'SR-1001', receiptToken: 'rt-token&x=1 +', currency: 'USD', grandTotal: 5500, subtotal: 5000, discountTotal: 0, shippingTotal: 500, taxTotal: 0, metadata: { contact: { email: 'buyer@example.com' } }, shippingAddress: A, billingAddress: null }, lines: [L()], account: ACCOUNTS[0], amount: 5500, attemptId: ATT, storefrontUrl: 'https://shop.example.com' }) as any;
  for (const r of FAULTS) await run(fixed(), r);
  for (const checkout_url of ['https://checkout.sezzle.com/x', 'http://sandbox.checkout.sezzle.com/x', 'https://sandbox.checkout.sezzle.com.evil.example/x', 'https://u:p@sandbox.checkout.sezzle.com/x', 'https://sandbox.checkout.sezzle.com', 'HTTPS://SANDBOX.checkout.sezzle.com:443/A?b=c%20d#e', 'https://sandbox.checkout.sezzle.com:8443/x', '//sandbox.checkout.sezzle.com/x', 'nope', '', 'https://evil.example/?https://sandbox.checkout.sezzle.com/'])
    await run(fixed(), { body: J({ order: { uuid: 'ord-1', checkout_url } }) });
  for (const url of [undefined, '', 'shop.example.com', 'https://Shop.Example.com:443/base/path?x#y', 'https://shop.example.com:8443', 'http://shop.example.com', 'http://localhost:3000', 'http://127.0.0.1', 'http://localhost', 'https://u:p@shop.example.com', 'https://u@shop.example.com', 'ftp://shop.example.com', 'https://münchen.example', 'https://', 'javascript:alert(1)', ' https://shop.example.com '])
    for (const acc of ACCOUNTS) { const i = fixed(); i.storefrontUrl = url; i.account = acc; await run(i); }
  for (const email of ['a@b.c', 'a@b', 'a b@c.d', 'a@b@c.d', '@b.c', 'a@.c', 'a@b.', 'a@b..c', 'a@.b.c', 'é@ü.ö', 'a@b.c\n', 'a @b.c']) { const i = fixed(); i.order.metadata.contact.email = email; await run(i); }
  for (const f of [(i: any) => { i.order.receiptToken = null; }, (i: any) => { i.order.currency = 'EUR'; }, (i: any) => { i.amount = 0; }, (i: any) => { i.amount = 5501; }, (i: any) => { i.lines = []; i.order.subtotal = 0; i.order.shippingTotal = 0; i.order.grandTotal = 0; }, (i: any) => { i.lines[0].quantity = -1; }, (i: any) => { i.lines[0].unitPrice = -1; },
    (i: any) => { i.lines = []; i.order.subtotal = 0; i.order.grandTotal = 500; i.amount = 500; }, (i: any) => { i.amount = 100; i.balance = true; }, (i: any) => { i.order.metadata = { contact: null }; }, (i: any) => { i.order.shippingAddress = 'x'; }]) { const i = fixed(); f(i); await run(i); }
  for (let i = 0; i < N * 6; i++) await run(base());
}, 600_000);

it('events and signatures', async () => {
  vi.useFakeTimers({ toFake: ['Date'] }); vi.setSystemTime(1_790_000_000_000);
  const s = () => pick(['ord-1', ' ord-2 ', '', ' ', null, undefined, 5, 'x'.repeat(250), '😀'.repeat(110), {}, 'é']);
  for (let i = 0; i < N * 30; i++) {
    const data: any = pick([{}, {}, {}, {}, null, undefined, 'x', [], 5]);
    if (data && typeof data === 'object' && !Array.isArray(data)) for (const k of ['uuid', 'order_uuid', 'sezzle_order_uuid', 'dispute_id', 'id', 'reference_id', 'order_reference_id', 'dispute_type', 'dispute_status', 'dispute_amount_in_cents', 'dispute_currency', 'dispute_due_date', 'due_date'])
      if (chance(0.4)) data[k] = k.endsWith('cents') || (k === 'dispute_id' && chance(0.5)) ? pick([500, 12.5, '500', null, 0, 1e21, -3]) : s();
    const payload = chance(0.03) ? pick([null, [], 'x', 5, {}]) : { uuid: s(), event: pick(['order.authorized', 'order.captured', 'order.refunded', 'dispute.merchant_input_requested', 'dispute.', 'disputed', ' order.x ', '', null, undefined]), data_type: pick(['order', 'dispute', undefined, ' dispute', 5]), data, created_at: 'x' };
    const out = normalizeSezzleEvent(JSON.parse(JSON.stringify(payload)));
    put('notice', { in: utf8(JSON.stringify(payload)), out });
  }
  const text = (b: string) => new Request('http://x/', { method: 'POST', body: Buffer.from(b, 'latin1') }).text();
  for (let i = 0; i < N * 10; i++) {
    const body = pick([J({ uuid: 'e' }), utf8('{"é":1}'), '', '\xff{}', utf8('﻿{}')]), key = pick(['k', 'k', 'sz é'].map(String));
    const good = createHmac('sha256', key).update(Buffer.from(chance(0.9) ? body : 'tampered', 'latin1')).digest('hex');
    const h = pick([good, good, good, good.toUpperCase(), good.slice(1), good + '00', ' ' + good, good + '\n', 'sha256=' + good, '', undefined, 'z'.repeat(64)]);
    put('signature', { in: { body, h: h ?? null, key }, out: verifySezzleSignature(await text(body), h, key) });
  }
  for (let i = 0; i < N * 30; i++) {
    const order = randomOrder(); const expect = { amount: 1234, currency: 'USD' };
    const cancelled = pick([null, null, 'policy:x', 'order_not_payable']);
    if (cancelled && chance(0.5) && order.authorization && !Array.isArray(order.authorization)) Object.assign(order, { reference_id: ATT, order_amount: money(1234) }, { authorization: { ...order.authorization,
      captures: chance(0.85) ? [] : list(cap), refunds: chance(0.9) ? [] : list(cap), releases: pick([[event(1234)], [event(1234)], [event(1000), event(234)], [event(1000)], [event(1234, 'e-1', 'EUR')], [event('1234')], [event(1234), event(0)], [{ uuid: 'e-1' }], []]) } });
    let status: string, decision: unknown;
    try { status = sezzleObservedStatus(order, expect); } catch { status = 'unreadable'; }
    const input = { payable: chance(0.6), ageMs: pick([0, 3_599_999, 3_600_000, 9e9]), sessionExpiryMs: 3_600_000, cancelled };
    decision = status === 'unreadable' ? null : decideSezzleRecovery({ order, attemptReference: ATT, ...expect, ...input }); // the status comes first in the job too
    put('decision', { in: { order: JSON.stringify(order), ...input }, out: { status, decision } });
  }
});
afterAll(() => { writeFileSync(process.env.FUZZ_OUT!, rows.join('\n') + '\n'); console.log(JSON.stringify(counts)); });
