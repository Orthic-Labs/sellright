/** Differential corpus for the Go gateway clients: the real TypeScript clients against a scripted loopback provider,
 *  plus their pure functions over random input. Synthetic keys only; nothing leaves loopback.
 *  It runs in a private copy of packages/api/src (this file in phase0/ beside it), never in the shared sandbox tree.
 *  FUZZ_OUT is a directory. The checked-in testdata was made with FUZZ_SEED=20261221 FUZZ_N=12; ENGINE_GATEWAY_CORPUS
 *  points the Go tests at a larger run. */
import { afterAll, beforeAll, it, vi } from 'vitest';
import { writeFileSync } from 'node:fs';
import https from 'node:https';
import http from 'node:http';
import { createHmac } from 'node:crypto';
import { provider, rng, utf8, type Reply } from './gateway-lib.js';

const KEYS = { STRIPE_SECRET_KEY_TEST: 'sk_test_synthetic', STRIPE_WEBHOOK_SECRET_TEST: 'whsec_synthetic', STRIPE_PUBLISHABLE_KEY_TEST: 'pk_test_synthetic',
  STRIPE_SECRET_KEY_LIVE: 'sk_live_synthetic', STRIPE_WEBHOOK_SECRET_LIVE: 'whsec_synthetic2', STRIPE_PUBLISHABLE_KEY_LIVE: 'pk_live_synthetic' };
vi.hoisted(() => { process.env.NODE_ENV = 'test'; process.env.DATABASE_URL ??= 'postgres://nobody@127.0.0.1:1/none_test'; });
Object.assign(process.env, KEYS);
// Every Stripe credential is set in the environment, so the store transaction reads nothing.
vi.mock('../src/db/client.js', async (o) => ({ ...await o<object>(), withStore: (_id: string, f: (tx: unknown) => unknown) => f({}) }));

import { createNmiProvider, nmiOrderReference } from '../src/payments/nmi.js';
import { queryNmiPaymentObserved } from '../src/payments/nmi-query.js';
import { isNmiTestCard, nmiQueryShowsTestCard } from '../src/payments/nmi-test-mode.js';
import * as stripe from '../src/payments/stripe.js';
import { precheckStripeSignature } from '../src/routes/payment-webhooks.js';
import { verifyNmiSignature } from '../src/routes/disputes.js';
import { GatewayNotConfiguredError, gatewayAccount, gatewayIdentity, gatewayModeFromConfig, assertGatewayEnvironment, configuredGatewayAccount } from '../src/payments/gateway-account.js';
import { paymentMethodSetting, isPaymentMethodEnabled, mergePaymentMethodSetting } from '../src/payments/provider.js';

const { int, pick, chance } = rng(Number(process.env.FUZZ_SEED ?? 1));
const N = Number(process.env.FUZZ_N ?? 600);
const rows: string[] = []; const counts: Record<string, number> = {};
const put = (kind: string, row: object) => { counts[kind] = (counts[kind] ?? 0) + 1; rows.push(JSON.stringify({ kind, ...row })); };
const STORE = '11111111-1111-4111-8111-111111111111', ATT = 'a1b2c3d4-0000-4000-8000-00000000000f';
let p: Awaited<ReturnType<typeof provider>>;
const deadlines = new Set<number>();
const realTimeout = AbortSignal.timeout.bind(AbortSignal), realRequest = https.request;
beforeAll(async () => {
  p = await provider();
  AbortSignal.timeout = (ms: number) => { deadlines.add(ms); return realTimeout(250); };
  (https as { request: unknown }).request = (o: http.RequestOptions) => {
    const r = http.request({ host: '127.0.0.1', port: p.port, method: o.method!, headers: o.headers!, path: `/${o.host}${o.path}` });
    const set = r.setTimeout.bind(r); r.setTimeout = (ms: number, cb?: () => void) => { deadlines.add(ms); return set(250, cb); };
    return r;
  };
});
afterAll(() => { p.close(); (https as { request: unknown }).request = realRequest; });
const transport = ((url: string, init: RequestInit) => { const u = new URL(url); return fetch(`${p.base}/${u.host}${u.pathname}`, init); }) as unknown as typeof fetch;
const nmi = createNmiProvider(transport);
/** metadata is compared byte for byte, so it travels as text. */
const flat = (r: any) => r && { state: r.state, providerRef: r.providerRef ?? null, errorMessage: r.errorMessage ?? null, metadata: r.metadata === undefined ? null : JSON.stringify(r.metadata) };
const record = async (kind: string, input: object, replies: Reply[], f: () => Promise<unknown>) => {
  const r = await p.run(replies, f);
  put(kind, { in: input, replies, requests: r.requests, ...(r.error !== undefined ? { error: r.error } : { out: r.value ?? null }) });
};
const FAULTS: Reply[] = [{ fault: 'drop' }, { fault: 'stall' }, { fault: 'partial', body: 'response=1&transactionid=9' }, { fault: 'stallbody', body: 'response=2' }];
const ODD: Reply[] = [{ body: '' }, { body: '<html><body>502 Bad Gateway</body></html>' }, { status: 500, body: 'response=2&responsetext=DECLINE' }, { status: 502, body: '<html>' }, { status: 503, body: '' },
  { status: 429, body: 'response=2' }, { status: 403, body: 'response=1&transactionid=5' }, { status: 302, headers: { location: 'https://elsewhere.example/' }, body: 'response=1&transactionid=5' }, { status: 307, headers: { location: '/x' } }, { status: 204 },
  { status: 201, body: 'response=1&transactionid=77' }, { pad: ['x', 1_048_577] }, { body: 'response=1&transactionid=8&pad=', pad: ['x', 1_048_576 - 31] }, { body: 'response=1&transactionid=8&pad=', pad: ['x', 1_048_576 - 30] }, { body: 'response=4&transactionid=5' }, { body: 'response=&transactionid=5' }, { body: 'response=11&transactionid=5' },
  { body: '{"response":"1"}' }, { body: 'RESPONSE=1&transactionid=5' }, { body: utf8('﻿response=1&transactionid=5') }, { body: '?response=1&transactionid=5' }, { body: 'response=1;transactionid=5' }, { body: 'response=2&response=1&transactionid=5' }, { body: ' response=1&transactionid=5' }, { body: 'response=1\r\n&transactionid=5' }];
const account = (o: object = {}) => ({ accountId: 'acct-1', storeId: STORE, method: 'nmi' as const, mode: 'test' as const, securityKey: 'synthetic key+/=&é~*', ...o });
const ACCOUNTS = [account(), account({ nmiEnvironment: 'production' }), account({ mode: 'live' }), account({ mode: 'live', nmiEnvironment: 'production' })];
const FORM = () => {
  const text = pick(['SUCCESS', 'DECLINED', 'Duplicate transaction REFID:123', 'duplicate', 'Authentication Failed', 'Invalid security_key', 'Merchant Inactive', 'Activity limit exceeded', 'Transaction already settled', 'batch closed', 'Original Transaction Not Found', 'too late', 'Insufficient funds <b>&"', 'Refusé   ', '%zz %4', '']);
  const f: string[] = [];
  const add = (k: string, v: string) => { if (chance(0.85)) f.push(k + '=' + (chance(0.8) ? new URLSearchParams({ v }).toString().slice(2) : utf8(v).replace(/[&+%]/g, ''))); };
  f.push('response=' + pick(['1', '1', '1', '2', '3', '3', '4', '']));
  add('responsetext', text); add('transactionid', pick(['12345', '12345', '12345', '', ' ', '9 9'])); add('response_code', pick(['100', '200', '300', '420', '461', '']));
  add('avsresponse', pick(['Y', 'N', 'C', 'Z', '', 'n'])); add('cvvresponse', pick(['M', 'N', 'P', '', 'n'])); add('authcode', '000');
  if (chance(0.05)) f.push('transactionid=second'); if (chance(0.05)) f.push('%72esponse=1'); if (chance(0.05)) f.push('\xff\xfe=%FF%C3%28');
  if (chance(0.2)) f.reverse();
  return f.join('&');
};
const sale = (o: object = {}) => ({ orderCode: 'SR-1001', storeId: STORE, attemptId: ATT, gateway: ACCOUNTS[0], amount: 1234, currency: 'USD', token: 'tok_synthetic', ...o });
const runSale = (i: any, replies: Reply[]) => record('nmi.sale', i, replies, async () => flat(await nmi.createPayment(i)));
const runRefund = (i: any, replies: Reply[]) => record('nmi.refund', i, replies, async () => flat(await nmi.refundPayment!(i)));
const OK = 'response=1&responsetext=SUCCESS&transactionid=12345&avsresponse=Y&cvvresponse=M&response_code=100';

it('NMI sales and refunds', async () => {
  for (const gateway of ACCOUNTS) for (const r of [{ body: OK }, ...FAULTS, ...ODD]) { await runSale(sale({ gateway }), [r]); await runRefund({ gateway, storeId: STORE, providerRef: '12345', amount: 1234, currency: 'USD', idempotencyKey: 'refund-1' }, [r]); }
  const live = ACCOUNTS[2], reject = OK.replace('avsresponse=Y', 'avsresponse=N');
  for (const v of [{ body: 'response=1' }, { body: 'response=2&responsetext=no' }, { body: 'response=3&responsetext=Transaction%20already%20settled' }, { body: 'response=3&responsetext=Authentication%20Failed' }, ...FAULTS, ...ODD.slice(0, 6)])
    for (const r of [{ body: 'response=1&transactionid=777' }, { body: 'response=1' }, { body: 'response=2' }, { body: 'response=3' }, FAULTS[0]!, FAULTS[1]!, ODD[2]!]) await runSale(sale({ gateway: live }), [{ body: reject }, v, r]);
  for (const o of [{ billingAddress: { line1: '1 Main St', line2: 'Apt #2 & "x"', city: 'Zürich', province: 'TX', postalCode: '78701', country: 'US', fullName: 'Not Sent', phone: '1' } },
    { billingAddress: { streetLine1: 'S1', line1: 'L1', streetLine2: null, line2: 'L2', city: 5, province: '', countryCode: 'GB', country: 'US' } }, { billingAddress: { streetLine1: 7, line1: 'L1' } }, { billingAddress: {} },
    { billingAddress: { line1: 'x'.repeat(254) + '😀y', city: '\n\t~*()\'!-._+ %' } }, { orderCode: 'C'.repeat(70) }, { orderCode: 'x'.repeat(63) + '😀' }, { orderCode: 'Ü 1' }, { attemptId: 'attempt-1' }, { attemptId: '-' },
    { amount: 1 }, { amount: 99 }, { amount: 100 }, { amount: 2147483647 }, { amount: 900719925474 }, { amount: 0 }, { amount: -5 }, { currency: 'usd' }, { currency: 'EUR' }, { storeId: 'other' }, { storeId: undefined }, { attemptId: undefined }, { attemptId: '' }, { gateway: undefined },
    { gateway: { ...ACCOUNTS[0], method: 'sezzle' } }, { gateway: { ...ACCOUNTS[0], securityKey: undefined } }, { gateway: account({ mode: 'live', nmiEnvironment: 'sandbox' }) }, { token: undefined }, { token: null }, { token: '' }, { token: '  ﻿' }, { token: 'x'.repeat(4096) }, { token: 'x'.repeat(4097) }, { token: '😀'.repeat(2049) },
    { token: { ccnumber: '4111111111111111' } }, { token: 5 }, { token: ['t'] }, { token: 'a b&c=d' }]) await runSale(sale(o), [{ body: OK }]);
  for (const o of [{ amount: 0 }, { currency: 'EUR' }, { providerRef: null }, { providerRef: '' }, { idempotencyKey: undefined }, { idempotencyKey: '' }, { storeId: 'other' }, { gateway: { ...ACCOUNTS[0], securityKey: undefined } }, { providerRef: 'a&b=c', idempotencyKey: 'x:y z' }])
    await runRefund({ gateway: ACCOUNTS[0], storeId: STORE, providerRef: '12345', amount: 500, currency: 'USD', idempotencyKey: 'refund-1', ...o }, [{ body: OK }]);
  for (let i = 0; i < N * 3; i++) {
    const gateway = pick(ACCOUNTS); await runSale(sale({ gateway, amount: int(1, 500000) }), [{ body: FORM() }, { body: FORM() }, { body: FORM() }]);
    if (i % 2) await runRefund({ gateway, storeId: STORE, providerRef: '12345', amount: int(1, 5000), currency: 'USD', idempotencyKey: 'refund-' + i }, [{ body: FORM() }]);
  }
  for (const a of ['SR-1', 'x'.repeat(60), '']) for (const b of [ATT, '', '---', 'ab-cd']) put('nmi.reference', { in: [a, b], out: nmiOrderReference(a, b) });
}, 600_000);

const xmlTx = () => {
  const el = (n: string, v: string, prob = 0.97) => chance(prob) ? `<${n}>${v}</${n}>` + (chance(0.01) ? `<${n}>${v}</${n}>` : '') : '';
  const act = () => `<action>${el('amount', pick(['12.34', '12.34', '12.34', '12.33', '12.340', '-12.34', '', '12', '1e1', '12.34 ']))}${el('action_type', pick(['sale', 'sale', 'sale', 'capture', 'auth', 'refund', 'void', 'credit', 'return', 'settle', 'Sale']))}${el('success', pick(['1', '1', '1', '0', '']))}</action>`;
  return `<transaction>${el('transaction_id', pick(['123', '123', '123', '124', '']))}${chance(0.3) ? '\n  ' : ''}${el('order_id', pick(['ref-1', 'ref-1', 'ref-1', ' ref-1 ', 'ref-2']))}${el('currency', pick(['USD', 'USD', 'USD', 'usd', '']))}${el('condition', pick(['complete', 'pendingsettlement', 'pendingsettlement', 'pending', 'failed', 'canceled', 'abandoned', 'in_progress', '']))}` +
    `${el('avs_response', pick(['Y', 'N', 'C', '']), 0.4)}${el('csc_response', pick(['M', 'N', '']), 0.4)}${el('cc_number', pick(['4xxxxxxxxxxx1111', '411111******1111', '424242******4242', '4111 11** **** 1111']), 0.4)}${el('cc_bin', pick(['411111', '424242', '41111111', '']), 0.4)}${el('last_name', pick(['Smith', 'A &amp; B', 'A & B', 'A&B', '<![CDATA[x & <y>]]>', '&#65;', '&#xe9;', 'é', '&bogus;']), 0.3)}${Array.from({ length: pick([0, 1, 1, 1, 1, 2]) }, act).join('')}</transaction>`;
};
const xmlDoc = () => pick(['', '', '<?xml version="1.0" encoding="UTF-8"?>\n', "<?xml version='1.0'?>", '\n', '\n<?xml version="1.0"?>', '<?xml version="1.1"?>', '<?xml encoding="UTF-8"?>', '<?xml version="1.0" encoding="ISO-8859-1"?>', '<!-- c -->', '<?xml-stylesheet href="x"?>', '﻿']) +
  pick(['<nm_response>', '<nm_response>', '<nm_response>', '<nm_response >', '<nm_response a="1">', '<nm_response a="1"b="2">', "<nm_response a='1' a='2'>", '<nm_response a=1>', '<nm_response a>', '<nm_response x:y="1">', '<nm_response xmlns:x="u" x:y="1">', '<nm_response xmlns="u">', '<NM_response>']) + Array.from({ length: pick([0, 1, 1, 1, 1, 1, 1, 1, 2]) }, xmlTx).join(pick(['', '\n', 'text', '<!-- x -->', '<other/>', '<?pi x?>'])) + pick(['</nm_response>', '</nm_response>', '</nm_response>', '</nm_response>\n', '</nm_response >', '', '</nm_response>x', '</nm_response><b/>', '</nm_response><!-- z -->']);
const mutate = (s: string) => { let t = s; for (let k = int(1, 3); k > 0; k--) { const i = int(0, t.length); t = pick([() => t.slice(0, i) + t.slice(i + int(1, 4)), () => t.slice(0, i) + pick(['<', '>', '&', '"', '/', ' ', '\r\n', '\r', '\u0085', '<!', ']]>', '<?', '�', '\u0001', '=', '--', '<![CDATA[', 'x', '1', ':', ' ']) + t.slice(i), () => t.slice(0, i), () => { const j = int(0, t.length); return t.slice(0, i) + t.slice(Math.min(i, j), Math.max(i, j)) + t.slice(i); }])(); } return t; };
it('NMI queries', async () => {
  const q = (o: object = {}) => ({ account: ACCOUNTS[0]!, orderReference: 'ref-1', amount: 1234, currency: 'USD', ...o }) as any;
  const run = (kind: string, i: any, replies: Reply[]) => record(kind, i, replies, async () => { const r = await queryNmiPaymentObserved(i, transport); return { ...flat(r.result), observed: r.observedStatus }; });
  const good = '<nm_response><transaction><transaction_id>123</transaction_id><order_id>ref-1</order_id><currency>USD</currency><condition>complete</condition><cc_number>411111******1111</cc_number><action><amount>12.34</amount><action_type>sale</action_type><success>1</success></action></transaction></nm_response>';
  for (const account of ACCOUNTS) for (const r of [{ body: good }, ...FAULTS, ...ODD, { body: '<!DOCTYPE x>' + good }, { body: good.replace('USD', '<!entity') }, { body: good, pad: [' ', 1_048_577 - good.length] }, { body: good, pad: [' ', 1_048_576 - good.length] }]) await run('nmi.query', q({ account, providerRef: pick([undefined, null, '123']) }), [r]);
  for (const o of [{ account: { ...ACCOUNTS[0], securityKey: undefined } }, { account: { ...ACCOUNTS[0], method: 'sezzle' } }, { orderReference: '' }, { account: account({ mode: 'live', nmiEnvironment: 'sandbox' }) }]) await run('nmi.query', q(o), [{ body: good }]);
  for (let i = 0; i < N * 8; i++) await run('nmi.query', q({ account: pick(ACCOUNTS), providerRef: pick([undefined, '123', '124']), ...(chance(0.25) ? { operation: 'refund' } : {}) }), [{ body: utf8(xmlDoc()) }]);
  for (let i = 0; i < N * 8; i++) await run('nmi.querymut', q({ providerRef: '123' }), [{ body: utf8(mutate(good)) }]);
  for (const bin of ['', '411111', '41111111', '411111111', '41111', '543111', '30205252', '679999', 'x11111']) for (const num of ['', '1111', '4xxx1111', '411111******1111', '4111 1111 1111 1111', '30205252489926', '341111*****1111', '5431111x1111', '********0019', '4111112222'])
    put('nmi.testcard', { in: [bin, num], out: nmiQueryShowsTestCard({ ccBin: bin, ccNumber: num }), same: isNmiTestCard(bin, num.slice(-4)) });
}, 600_000);

const J = (v: unknown) => utf8(JSON.stringify(v));
const PI = (o: object = {}) => ({ id: 'pi_1', object: 'payment_intent', amount: 1234, currency: 'usd', status: 'succeeded', client_secret: 'pi_1_secret_x', metadata: { orderCode: 'SR-1', storeId: STORE }, latest_charge: { id: 'ch_1', payment_method_details: { card: { brand: 'visa', last4: '4242' } } }, ...o });
const randomPI = () => { const o: any = PI({ amount: pick([1234, 1234, 1234, 1235, '1234', null, 1234.5, 0]), currency: pick(['usd', 'usd', 'USD', 'eur']), status: pick(['succeeded', 'succeeded', 'requires_capture', 'processing', 'requires_action', 'requires_payment_method', 'requires_confirmation', 'canceled', 'brand_new', undefined]),
  metadata: pick([{ orderCode: 'SR-1' }, { orderCode: 'SR-1', storeId: STORE }, { orderCode: 'SR-2' }, {}, null, undefined, { ordercode: 'SR-1' }]),
  latest_charge: pick(['ch_9', null, undefined, {}, { id: 5 }, { id: 'ch_1' }, ...['visa', 'amex', 'mastercard', 'discover', 'diners', 'jcb', 'unionpay', 'cartes_bancaires', 'eftpos_au', 'interac', 'other', 7].map((brand) => ({ id: 'ch_1', payment_method_details: { card: { brand, last4: pick(['4242', '42', '４２４２', 4242, undefined]) } } }))]) });
  if (chance(0.05)) delete o.id; if (chance(0.05)) { o.Amount = 1234; delete o.amount; } return o; };
const ERR = (status: number, error: object, headers = {}): Reply => ({ status, headers: { 'request-id': 'req_1', ...headers }, body: J({ error }) });
const card = { type: 'card_error', code: 'card_declined', decline_code: 'generic_decline', message: 'Your card was declined.' };
const bad = [ERR(400, { type: 'invalid_request_error', message: "No such payment_intent: 'pi_x'" }), ERR(401, { type: 'invalid_request_error', message: 'Invalid API Key provided: sk_test_****etic' }), ERR(402, card), ERR(403, { message: 'no' }), ERR(404, {}), ERR(429, { type: 'rate_limit' }),
  { status: 400, body: J({ error: 'invalid_grant', error_description: 'gone' }) }, { status: 400, body: J({ error: 'invalid_grant' }) }, { body: '' }, { body: '<html>' }, { status: 302, headers: { location: 'https://elsewhere.example' }, body: '<html>' }, { body: '{"id":' }, { body: utf8('﻿{}') }, { status: 400, body: '{}' }, { body: J({ error: null, ...PI() }) }, { body: J({ error: '', ...PI() }) }, { body: 'null' }, { body: '{"error":true}' }, ERR(400, { code: 'rate_limit', message: 'slow' }), ERR(400, { type: 'idempotency_error', message: 'reused' }), ERR(404, { type: 'idempotency_error' }), ERR(200, { message: 'odd' }), { status: 400, body: J({ error: 'invalid_request' }) }, { fault: 'partial', body: '{"id":"pi_1"' }, { fault: 'stallbody', body: '{"id":"pi_1"' }] as Reply[];
const RETRIED: Reply[] = [{ fault: 'drop' }, { fault: 'stall' }, ERR(500, { type: 'api_error', message: 'boom' }), { status: 503, body: '<html>' }, ERR(409, { message: 'lock' }), { status: 500, body: '{}' }, ERR(400, { message: 'again' }, { 'stripe-should-retry': 'true' })];
const NOT_RETRIED = [ERR(500, { message: 'final' }, { 'stripe-should-retry': 'false' }), ERR(409, { message: 'final' }, { 'stripe-should-retry': 'false' })];
it('Stripe calls', async () => {
  const pay = (i: any, r: Reply[]) => record('stripe.pay', i, r, async () => flat(await stripe.stripeProvider.createPayment(i)));
  const refund = (i: any, r: Reply[]) => record('stripe.refund', i, r, async () => flat(await stripe.stripeProvider.refundPayment!(i)));
  const P = (o: object = {}) => ({ orderCode: 'SR-1', storeId: STORE, amount: 1234, currency: 'USD', token: 'pi_1', stripeMode: 'test', ...o });
  const R = (o: object = {}) => ({ storeId: STORE, providerRef: 'pi_1', amount: 500, currency: 'USD', stripeMode: 'test', idempotencyKey: 'refund-attempt-1', ...o });
  const good: Reply = { body: J(PI()) }, refunded = (status?: string): Reply => ({ body: J({ id: 're_1', object: 'refund', amount: 500, status }) });
  for (const o of [{}, { stripeMode: 'live' }, { stripeMode: undefined }, { storeId: undefined }, { token: undefined }, { token: null }, { token: '' }, { token: {} }, { token: { paymentIntentId: 'pi_1' } }, { token: { paymentIntentId: '' } }, { token: "pi_1/../x?y=z&é !*'()~" }, { amount: 1 }, { currency: 'eur' }, { orderCode: 'SR-2' }]) await pay(P(o), [good]);
  for (const o of [{}, { stripeMode: 'live' }, { stripeMode: undefined }, { storeId: undefined }, { providerRef: null }, { providerRef: '' }, { idempotencyKey: undefined }, { idempotencyKey: 'a b:c/é&[x]'.replace('é', 'e') }]) await refund(R(o), [refunded('succeeded')]);
  for (const o of [{ id: 'pi_2' }, { id: undefined }, { id: 5 }, { amount: undefined }, { amount: '1234' }, { amount: null }, { currency: undefined }, { currency: '' }, { currency: null }, { status: undefined }, { status: '' }, { status: 'brand_new' }, { metadata: undefined }, { amount: 1 }]) await pay(P(), [{ body: J(PI(o)) }]);
  await pay(P(), [{ body: '{}' }]);
  for (const s of ['pending', 'requires_action', 'failed', 'canceled', 'new_status', undefined]) await refund(R(), [refunded(s)]);
  await refund(R(), [{ body: '{}' }]);
  for (const r of [...bad, ...NOT_RETRIED]) { await pay(P(), [r]); await refund(R(), [r]); }
  for (const a of RETRIED) { for (const b of [good, ...RETRIED, bad[2]!, bad[9]!]) await pay(P(), [a, b]); for (const b of [refunded('succeeded'), ...RETRIED, bad[2]!, bad[9]!]) await refund(R(), [a, b]); }
  const slim = (i: any) => i && ({ id: i.id ?? null, amount: i.amount ?? null, currency: i.currency ?? null, status: i.status ?? null, orderCode: i.metadata?.orderCode ?? null });
  for (const r of [[good], [bad[0]!], [RETRIED[2]!, good], [{ body: J(PI({ last_payment_error: { message: 'declined' } })) }]]) await record('stripe.retrieve', { id: 'pi_1' }, r, async () => { const i = await stripe.retrieveStripeIntent(STORE, 'test', 'pi_1'); return { ...slim(i), lastError: i.last_payment_error?.message ?? null }; });
  for (const r of [[{ body: J(PI({ status: 'canceled' })) }], [bad[0]!, good], [RETRIED[0]!, RETRIED[0]!, good], [bad[9]!, good], [bad[0]!, bad[0]!]]) await record('stripe.cancel', { id: 'pi_1' }, r, async () => slim(await stripe.cancelStripeIntent(STORE, 'test', 'pi_1')));
  const page = (data: unknown[], o: object = {}): Reply => ({ body: J({ object: 'search_result', data, has_more: false, ...o }) });
  for (const [code, r] of [['SR-1', [page([])]], ['SR-1', [page([PI(), PI({ metadata: { orderCode: 'SR-1', storeId: 'x' } }), PI({ metadata: null }), PI({ id: 'pi_2' })])]], ["o'b\\r é", [page([])]], ['SR-1', [page([PI()], { has_more: true, next_page: 'p 2' }), page([PI({ id: 'pi_3' })])]], ['SR-1', [page([PI()], { has_more: true, next_page: null })]],
    ['SR-1', Array.from({ length: 6 }, () => page([PI()], { has_more: true, next_page: 'n' }))], ['SR-1', [bad[5]!]], ['SR-1', [page([PI()], { has_more: true, next_page: 'n' }), bad[0]!]]] as Array<[string, Reply[]]>) await record('stripe.search', { orderCode: code }, r, async () => (await stripe.searchStripeIntentsForOrder(STORE, 'test', code)).map(slim));
  for (const r of [[page([])], [page([{ id: 're_1', amount: 5, status: 'succeeded', metadata: { a: 'b' }, payment_intent: 'pi_1' }, { id: 're_2', amount: 6, status: null, metadata: null, payment_intent: { id: 'pi_1' } }])], [bad[0]!]]) await record('stripe.refunds', { id: 'pi_1' }, r, async () => (await stripe.listStripeRefunds(STORE, 'test', 'pi_1')).map((x) => ({ id: x.id, amount: x.amount, status: x.status, metadata: x.metadata ?? {}, pi: typeof x.payment_intent === 'string' ? x.payment_intent : x.payment_intent?.id ?? null })));
  for (const i of [{ orderCode: 'SR-1', storeId: STORE, amount: 1234, currency: 'USD', mode: 'test', idempotencyKey: 'pi:order:1' }, { orderCode: "Ü '1' [x]", storeId: STORE, amount: 1, currency: 'eur', mode: 'live' }] as any[]) for (const r of [[good], [RETRIED[0]!, good], [bad[2]!], [{ body: J(PI({ client_secret: null })) }]]) await record('stripe.create', i, r, () => stripe.createPaymentIntent(i));
  const co = { priceId: 'price_1', successUrl: 'https://shop.example/a?s={CHECKOUT_SESSION_ID}', cancelUrl: 'https://shop.example/a?canceled=1' };
  for (const i of [{ ...co, customerEmail: 'a+b@example.test', metadata: { storeId: STORE, orderCode: 'SR-1', customerId: 'c1' }, idempotencyKey: 'subscribe:SR-1' }, { ...co, metadata: { storeId: STORE, orderCode: 'SR-1' } }] as any[]) for (const r of [[{ body: J({ id: 'cs_1', url: 'https://checkout.example/x' }) }], [{ body: J({ id: 'cs_1', url: null }) }], [bad[0]!]]) await record('stripe.checkout', i, r, () => stripe.createSubscriptionCheckout(STORE, 'test', i));
  for (const r of [[{ body: J({ id: 'bps_1', url: 'https://portal.example/x' }) }], [bad[0]!]]) await record('stripe.portal', { customerId: 'cus_1', returnUrl: 'https://shop.example/account' }, r, () => stripe.createBillingPortal(STORE, 'test', { customerId: 'cus_1', returnUrl: 'https://shop.example/account' }));
  for (let i = 0; i < N * 10; i++) { const pi = randomPI(), input: any = { orderCode: 'SR-1', amount: 1234, currency: pick(['USD', 'usd', 'EUR']), stripeMode: pick(['test', 'live', undefined]) }; put('stripe.verify', { in: { pi, ...input }, out: flat(stripe.verifyIntent(pi, input)) }); }
}, 600_000);

it('signatures', async () => {
  const now = 1_790_000_000, wh = 'whsec_synthetic', key = 'nmi-signing-synthetic';
  vi.useFakeTimers({ toFake: ['Date'] }); vi.setSystemTime(now * 1000 + 400);
  const mac = (k: string, t: unknown, b: Buffer) => createHmac('sha256', k).update(`${t}.`).update(b).digest('hex');
  const bodies = [J({ id: 'evt_1', object: 'event', type: 'refund.updated', data: { object: { id: 're_1' } } }), utf8('{"id":"evt_é","type":"x","data":{"object":{}}}'), '{"id":1', '', '{}', J({ object: 'v2.core.event', id: 'e' }), '\xff{}', utf8('﻿{}'), ' {"id":"evt_2" } '];
  // The route hashes the body as decoded text, so the oracle decodes it the same way.
  const text = (b: string) => new Request('http://x/', { method: 'POST', body: Buffer.from(b, 'latin1') }).text();
  for (let i = 0; i < N * 10; i++) {
    const body = chance(0.6) ? bodies[0]! : pick(bodies), t = now + pick([0, 0, 0, 0, -10, -299, -300, -301, 299, 300, 301, -100000, 100000]), b = Buffer.from(body, 'latin1');
    const good = mac(pick([wh, wh, wh, wh, 'whsec_other']), t, chance(0.95) ? b : Buffer.from('tampered')), junk = '0'.repeat(64);
    const ts = pick([`${t}`, `${t}`, `${t}`, `${t}`, `${t}`, `0${t}`, ` ${t}`, `${t} `, `+${t}`, `${t}x`, '', '-1', 'abc']);
    let h = pick([`t=${ts},v1=${good}`, `t=${ts},v1=${good}`, `t=${ts},v1=${good},v0=${junk}`, `t=${ts},v1=${junk},v1=${good}`, `t=${ts},v1=${good},v1=${junk}`, `v1=${good},t=${ts}`, `t=${ts}, v1=${good}`, ` t=${ts},v1=${good}`, `t=${ts},v1=${good} `, `t=${ts},v1=${good.toUpperCase()}`, `t=${ts},v1=${good.slice(1)}`, `t=${ts},v1=${good}0`, `t=${ts},v0=${good}`, `t=${ts}`, `v1=${good}`, '', '  ',
      `t=${ts},${Array(8).fill(`v1=${junk}`).join(',')},v1=${good}`, `t=${ts},${Array(7).fill(`v1=${junk}`).join(',')},v1=${good}`, `t=${now - 9999},t=${ts},v1=${good}`, `t=${ts},t=${now - 9999},v1=${good}`, `t=${ts},t,v1=${good}`, `t=${ts},v1,v1=${good}`, `t=${ts},v1=${good}=x`, `t=${ts},=x,v1=${good}`, `t=${ts},v1=${good},x=${'y'.repeat(4096)}`, `T=${ts},V1=${good}`, `t=${ts};v1=${good}`]);
    const secret = pick([wh, wh, wh, wh, wh, wh, '', ' \t', ' ' + wh]);
    const shape = precheckStripeSignature(h); let ok = false, event: unknown = null;
    if (shape === 'ok') try { event = stripe.verifyStripeWebhook(await text(body), h, secret); ok = true; } catch { /* rejected */ }
    put('sig.stripe', { in: { body, h, secret, nowMs: now * 1000 + 400 }, shape, out: ok, event: ok ? [(event as any).id ?? null, (event as any).type ?? null] : null });
    const sig = mac(pick([key, key, key, 'other']), pick([t, t, t, `0${t}`]), b);
    h = pick([`t=${t},s=${sig}`, `t=${t},s=${sig}`, `t=${t},s=${sig}`, `T=${t},S=${sig.toUpperCase()}`, `t=0${t},s=${sig}`, `t=${t},s=${sig},s=${sig}`, `s=${sig},t=${t}`, `t=${t},s=${sig.slice(2)}`, `t=${t},s=${sig}00`, `t=${t}, s=${sig}`, `t=${t},ſ=${sig}`, `t=${t}\n,s=${sig}`, `t=${t},s=${sig}\n`, '', `t=-${t},s=${sig}`, `t=${t},s=`, `t=${t},s=zz`]);
    const k = pick([key, key, key, '']);
    put('sig.nmi', { in: { body, h, secret: k, nowMs: now * 1000 + 400 }, out: verifyNmiSignature(await text(body), h, k) });
  }
  vi.useRealTimers();
});

it('configuration', () => {
  const tryIt = (f: () => unknown) => { try { return { out: f() ?? null }; } catch (e) { return { error: (e as Error).message, notConfigured: e instanceof GatewayNotConfiguredError }; } };
  const vals = [undefined, null, '', ' ', 'x', ' acct-1 ', 'acct-1', 5, true, 'y'.repeat(128), 'y'.repeat(129)];
  const prof = () => { const o: any = { accountId: 'acct-1', storeId: STORE, method: 'nmi', mode: pick(['test', 'live']), securityKey: 'k' };
    for (let k = pick([0, 0, 1, 2]); k > 0; k--) { const f = pick(['accountId', 'storeId', 'method', 'mode', 'nmiEnvironment', 'securityKey', 'tokenizationKey', 'publicKey', 'privateKey', 'unknown', 'AccountId']); const v = pick([...vals, 'sandbox', 'production', 'sezzle', 'nmi', 'live', STORE, STORE.toUpperCase(), '11111111-1111-9111-8111-111111111111', '00000000-0000-0000-0000-000000000000', 'ffffffff-ffff-ffff-ffff-ffffffffffff']); if (v === undefined) delete o[f]; else o[f] = v; } return o; };
  const full = (a: any) => ({ ...gatewayIdentity(a), keys: [a.securityKey ?? '', a.tokenizationKey ?? '', a.publicKey ?? '', a.privateKey ?? ''] });
  for (let i = 0; i < N * 5; i++) {
    const source = chance(0.03) ? pick(['', '{}', 'null', '[null]', '[1]', '[[]]', 'x', '[]', ' [] ']) : JSON.stringify(Array.from({ length: pick([0, 1, 1, 1, 2, 2, 3]) }, prof));
    const [id, method, mode] = [pick(['acct-1', 'acct-1', 'x', '']), pick(['nmi', 'nmi', 'sezzle']) as 'nmi', pick([undefined, 'test', 'live']) as 'test'];
    put('config.account', { in: { source, id, method, mode: mode ?? '' }, ...tryIt(() => full(gatewayAccount(STORE, method, id, mode, source))) });
    const m = () => pick([true, false, null, 'true', 1, [], [true], {}, { enabled: true }, { enabled: 'true' }, { enabled: true, mode: 'live' }, { mode: 'live' }, { enabled: true, mode: 'bogus', live: { verifiedAt: 'x' } }, { Enabled: true }, { enabled: false, test: { verifiedAt: 'y' } }]);
    const config: any = chance(0.08) ? pick([null, [], 'x', 5, {}]) : { payments: chance(0.05) ? pick([null, [], 'x']) : { nmi: m(), stripe: m() }, stripe: pick([undefined, null, { mode: 'live' }, { mode: 'test' }, { mode: 'LIVE' }, 'live']), paymentAccounts: pick([undefined, null, { nmi: 'acct-1' }, { nmi: '' }, { nmi: 5 }, 'x']) };
    const meth = pick(['nmi', 'stripe', 'paypal', 'constructor']), patch: any = pick([true, false, {}, { enabled: true }, { enabled: false, mode: 'live' }, { mode: 'test' }]), existing = m();
    put('config.method', { in: { config, method: meth, patch, existing }, out: { setting: paymentMethodSetting(config, meth), enabled: isPaymentMethodEnabled(config, meth), mode: gatewayModeFromConfig(config, 'nmi'), stripeMode: stripe.stripeModeFromConfig(config), merged: mergePaymentMethodSetting(existing, patch) } });
    const acc: any = account({ mode: pick(['test', 'live']), nmiEnvironment: pick([undefined, 'production']) }), ident = pick([null, {}, { nmiEnvironment: null }, { nmiEnvironment: 'sandbox' }, { nmiEnvironment: 'production' }, { nmiEnvironment: 'x' }, { nmiEnvironment: 5 }, 'x']);
    put('config.environment', { in: { account: acc, identity: ident }, ...tryIt(() => { assertGatewayEnvironment(acc, ident); return 'ok'; }) });
  }
  put('config.selection', { in: {}, ...tryIt(() => configuredGatewayAccount(STORE, 'nmi', {})) });
  const ks = ['', 'sk_test_1', 'sk_live_1', 'rk_live_1', 'rk_test_1', 'pk_test_1', 'pk_live_1', 'xsk_test_1', 'sk_1'];
  for (const s of ks) for (const k of ks) for (const mode of ['test', 'live'] as const) put('config.stripekeys', { in: { secretKey: s, publishableKey: k, mode }, out: [stripe.stripeConfiguredFromCreds({ secretKey: s }, mode), stripe.stripePublishableFromCreds({ publishableKey: k }, mode) ?? ''] });
});
it('writes the corpus', () => {
  put('deadlines', { out: [...deadlines].sort((a, b) => a - b) });
  for (const part of ['nmi', 'stripe', 'config']) writeFileSync(`${process.env.FUZZ_OUT}/${part}.jsonl`, rows.filter((r) => new RegExp(`^\\{"kind":"(?:${part}\\.|sig\\.${part}"|deadlines)`).test(r)).join('\n') + '\n');
  console.log(rows.length, JSON.stringify(counts));
});
