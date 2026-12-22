/** Pays, declines, refunds and reconciles real orders through the real Stripe API in TEST mode, against one running engine
 *  or two that share a database (writer handoff). The browser's part, confirming a card, is done here with Stripe's own test
 *  payment methods. Every claim about money is read back from Stripe, not from the engine.
 *  Usage: stripe-test-mode.mjs <base for odd steps> [base for even steps]
 *  Needs STRIPE_SECRET_KEY_TEST (sk_test_ only), STRIPE_WEBHOOK_SECRET_TEST and a database seeded with journey.sql. */
import { createHmac, randomUUID } from 'node:crypto';

const key = process.env.STRIPE_SECRET_KEY_TEST ?? '';
if (!key.startsWith('sk_test_')) throw new Error('refusing to run without a Stripe TEST key');
const bases = process.argv.slice(2);
let calls = 0, bad = 0, checks = 0;
const run = randomUUID().slice(0, 8);

async function stripe(method, path, form) {
  const r = await fetch('https://api.stripe.com/v1' + path, { method, headers: { authorization: `Bearer ${key}`, 'content-type': 'application/x-www-form-urlencoded' }, body: form && new URLSearchParams(form) });
  const j = await r.json();
  if (j.livemode) throw new Error('a live object: stopping');
  return { status: r.status, ...j };
}
async function call(method, path, body, headers = {}) {
  const base = bases[calls++ % bases.length];
  const r = await fetch(base + path, { method, headers: { 'x-store-slug': 'phase0-shop', 'x-real-ip': `198.51.100.${1 + (calls % 250)}`, ...(body === undefined ? {} : { 'content-type': 'application/json' }), ...headers },
    body: body === undefined ? undefined : typeof body === 'string' ? body : JSON.stringify(body) });
  const text = await r.text(); let j; try { j = JSON.parse(text); } catch { j = { text }; }
  return { status: r.status, ...j };
}
const check = (name, got, want) => {
  checks++; const g = JSON.stringify(got), w = JSON.stringify(want);
  if (g !== w) { bad++; console.log(`FAIL ${name}\n     got  ${g}\n     want ${w}`); } else console.log(`ok   ${name}: ${g}`);
};
const to = { fullName: 'Synthetic Buyer', line1: '1 Test St', city: 'Austin', province: 'TX', postalCode: '78701', country: 'US' };
const admin = { authorization: 'Bearer journey-admin' };

async function order(quantity = 1) {
  const o = await call('POST', '/v1/shop/checkout', { items: [{ sku: 'E2E-INSTOCK-1', quantity }], email: `buyer-${run}@example.com`, shippingAddress: to, shippingMethodCode: 'e2e-flat' }, { 'idempotency-key': randomUUID() });
  if (!o.code) throw new Error('no order: ' + JSON.stringify(o));
  return { code: o.code, total: o.grandTotal, rt: o.receiptToken, h: { 'x-receipt-token': o.receiptToken } };
}
const mint = async (o) => { const r = await call('POST', `/v1/shop/orders/${o.code}/payment-intent`, {}, o.h); o.secret = r.clientSecret; o.pi = r.clientSecret?.split('_secret')[0]; o.minted = r; return o; };
const confirm = (o, card) => stripe('POST', `/payment_intents/${o.pi}/confirm`, { payment_method: card, return_url: 'https://shop.example.net/return' });
const pay = (o) => call('POST', `/v1/shop/orders/${o.code}/pay`, { method: 'stripe', token: { paymentIntentId: o.pi } }, o.h);
const state = async (o) => { const r = await call('GET', `/v1/shop/orders/${o.code}/state?rt=${encodeURIComponent(o.rt)}`); return r.state ?? r; };
const refund = (o, body, idem = randomUUID()) => call('POST', `/v1/admin/orders/${o.code}/refund`, { idempotencyKey: idem, ...body }, admin);
/** What Stripe itself says happened to the money of one order. */
async function money(o) {
  const pi = await stripe('GET', `/payment_intents/${o.pi}`), refunds = await stripe('GET', `/refunds?payment_intent=${o.pi}&limit=100`);
  const charges = await stripe('GET', `/charges?payment_intent=${o.pi}&limit=100`);
  return { status: pi.status, received: pi.amount_received, charges: charges.data.filter((c) => c.paid && c.captured).length, refunds: refunds.data.length, refunded: refunds.data.filter((r) => r.status !== 'failed').reduce((n, r) => n + r.amount, 0) };
}
async function webhook(o, type) {
  let event; for (let i = 0; i < 15 && !event; i++) { event = (await stripe('GET', `/events?type=${type}&limit=50`)).data.find((e) => e.data.object.id === o.pi || e.data.object.payment_intent === o.pi); if (!event) await new Promise((r) => { setTimeout(r, 1000); }); }
  if (!event) throw new Error(`Stripe lists no ${type} for the order`);
  const raw = JSON.stringify(event), t = Math.floor(Date.now() / 1000), v1 = createHmac('sha256', process.env.STRIPE_WEBHOOK_SECRET_TEST).update(`${t}.${raw}`).digest('hex');
  return call('POST', '/v1/webhooks/stripe', raw, { 'stripe-signature': `t=${t},v1=${v1}`, 'x-store-slug': 'phase0-shop' });
}

{ const o = await mint(await order(2)); check('an intent for the order total', (await stripe('GET', `/payment_intents/${o.pi}`)).amount, o.total);
  const again = { ...o }; await mint(again); check('asking again gives the same intent', again.pi, o.pi);
  await pay(o); check('not paid before the card', await state(o), 'PendingPayment');
  check('card accepted by Stripe', (await confirm(o, 'pm_card_visa')).status, 'succeeded'); check('paid', (await pay(o)).state, 'Paid');
  const more = await Promise.all([1, 2, 3, 4].map(() => pay(o))); check('paying again changes nothing', [...new Set(more.map((r) => r.state ?? r.error?.code))], ['Paid']);
  check('one charge of the full amount', await money(o), { status: 'succeeded', received: o.total, charges: 1, refunds: 0, refunded: 0 });
  const idem = randomUUID(); const first = await refund(o, { amount: 500, restock: false }, idem); check('partial refund', [first.status, first.refundState ?? first.error], [200, 'Settled']);
  await refund(o, { amount: 500, restock: false }, idem); check('the same refund again moves nothing', (await money(o)).refunded, 500);
  check('more than was paid is refused', (await refund(o, { amount: o.total, restock: false })).status, 409);
  const rest = await Promise.all([1, 2, 3].map(() => refund(o, { restock: true }))); check('three staff refund the rest at once: one wins', rest.map((r) => r.status).sort(), [200, 409, 409]);
  check('all of it went back once', await money(o), { status: 'succeeded', received: o.total, charges: 1, refunds: 2, refunded: o.total }); check('order refunded', await state(o), 'Refunded'); }

{ const o = await mint(await order()); const no = await confirm(o, 'pm_card_chargeDeclined'); check('Stripe declines the card', no.error?.code, 'card_declined'); const r = await pay(o); check('a decline does not pay the order', [r.state, await state(o)], ['PendingPayment', 'PendingPayment']);
  await mint(o); check('another card on the same order', (await confirm(o, 'pm_card_mastercard')).status, 'succeeded'); check('paid after a decline', (await pay(o)).state, 'Paid'); check('one charge', (await money(o)).charges, 1); }

{ const o = await mint(await order()); check('the bank asks for a check', (await confirm(o, 'pm_card_threeDSecure2Required')).status, 'requires_action'); await pay(o); check('waiting for the bank is not paid', await state(o), 'PendingPayment'); check('nothing charged', (await money(o)).charges, 0); }

{ const o = await order(); const many = await Promise.all([1, 2, 3, 4, 5].map(() => mint({ ...o }))); const ids = [...new Set(many.map((m) => m.pi).filter(Boolean))]; check('five requests at once give one intent', ids.length, 1); o.pi = ids[0];
  await confirm(o, 'pm_card_visa'); const r = await Promise.all([1, 2, 3, 4, 5, 6].map(() => pay(o))); check('six payments at once', [...new Set(r.map((x) => x.state ?? x.error?.code))], ['Paid']); check('one charge', (await money(o)).charges, 1); }

{ const o = await mint(await order()); await confirm(o, 'pm_card_visa'); check('browser closed after paying: reading the order finds it', await state(o), 'Paid'); }

{ const o = await mint(await order()); await confirm(o, 'pm_card_visa'); check('only the webhook arrives', (await webhook(o, 'payment_intent.succeeded')).status, 200); check('paid by the webhook', await state(o), 'Paid');
  check('the browser comes later', (await pay(o)).state, 'Paid'); check('one charge', (await money(o)).charges, 1);
  await stripe('POST', '/refunds', { payment_intent: o.pi, amount: 300 }); check('refund made in the Stripe dashboard', (await webhook(o, 'charge.refunded')).status, 200); await webhook(o, 'charge.refunded');
  check('it counts once here', (await refund(o, { amount: o.total - 299, restock: false })).status, 409); check('the rest can go back', (await refund(o, { amount: o.total - 300, restock: false })).status, 200); check('returned in full', (await money(o)).refunded, o.total); }

{ const o = await mint(await order()); await confirm(o, 'pm_card_createDispute'); await pay(o); check('paid with a card that is disputed later', await state(o), 'Paid'); check('dispute event', (await webhook(o, 'charge.dispute.created')).status, 200);
  const list = await call('GET', '/v1/admin/disputes', undefined, admin); check('staff see the dispute once', (list.items ?? list.disputes ?? []).filter((d) => d.orderCode === o.code || d.code === o.code).length, 1); }

console.log(`\n${bases.length === 1 ? 'one engine' : 'two engines taking turns'}: ${checks} checks, ${bad} failed, ${calls} requests`);
process.exit(bad ? 1 : 0);
