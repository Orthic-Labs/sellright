/** Differential corpus for the Go pricing core: random inputs priced by the real TypeScript functions. */
import { it } from 'vitest';
import { writeFileSync } from 'node:fs';
import { calculatePromotionStack } from '../src/money/promotion-stack.js';
import { calculateOrderTotals } from '../src/money/totals.js';
import { evaluatePromotionConditions } from '../src/money/coupon.js';
import { resolveTaxRate } from '../src/money/tax.js';

let seed = Number(process.env.FUZZ_SEED ?? 1);
const rnd = () => { seed |= 0; seed = seed + 0x6D2B79F5 | 0; let t = Math.imul(seed ^ seed >>> 15, 1 | seed); t = t + Math.imul(t ^ t >>> 7, 61 | t) ^ t; return ((t ^ t >>> 14) >>> 0) / 4294967296; };
const int = (lo: number, hi: number) => lo + Math.floor(rnd() * (hi - lo + 1));
const pick = <T>(xs: readonly T[]): T => xs[int(0, xs.length - 1)]!;
const chance = (p: number) => rnd() < p;
const hex = () => Array.from({ length: 64 }, () => '0123456789abcdef'[int(0, 15)]).join('');
const price = () => pick([() => int(0, 5), () => int(1, 999), () => int(1000, 99999), () => pick([101, 333, 999, 1, 2, 3, 2500]), () => int(100000, 5000000)])();
const RATES = [0, 0, 875, 1000, 2000, 725, 1, 9999, 1900];
const CODES = ['SAVE10', 'save10', 'Été', 'ÉTÉ', 'ΟΔΟΣ', 'οδος', 'VIP', ' VIP ', 'İX', 'credit-1', 'X'];
const TAGS = ['a', 'b', 'c'];
const cond = (): any => pick([
  () => ({ code: 'minimum_order_amount', args: [{ name: 'amount', value: pick([String(int(0, 20000)), '1e3', '0x10', ' 500 ', '', 'abc', '12.5', '-1', '1_0', 'Infinity']) }, ...(chance(0.4) ? [{ name: 'taxInclusive', value: pick(['true', 'false', 'yes']) }] : [])] }),
  () => ({ code: 'verified_customer', args: [{ name: 'categories', value: pick(['["MILITARY"]', '["TEACHER","MILITARY"]', '[]', '{}', 'nope', '[1]']) }] }),
  () => ({ code: 'at_least_n_with_tags', args: [{ name: 'tags', value: JSON.stringify([pick(TAGS)]) }, ...(chance(0.7) ? [{ name: 'minimum', value: pick(['1', '2', '3', '0', '1.5']) }] : [])] }),
  () => ({ code: 'at_least_n_products', args: [{ name: 'productIds', value: JSON.stringify(['p' + int(0, 3)]) }, { name: 'minimum', value: String(int(1, 3)) }] }),
  () => ({ code: 'at_least_n_in_collections', args: [{ name: 'collectionIds', value: JSON.stringify(['c' + int(0, 2)]) }] }),
  () => ({ code: 'mystery' }), () => ({ args: [] }), () => 'text', () => null, () => ({ code: 'verified_customer', args: 'x' }), () => ({ code: 'minimum_order_amount', args: null }),
])();
const conditions = (): any => chance(0.55) ? pick([null, []]) : chance(0.05) ? pick([{}, 'x', 5]) : Array.from({ length: int(1, 2) }, cond);
const items = () => Array.from({ length: int(0, 4) }, () => ({ quantity: int(0, 4), productId: 'p' + int(0, 3), tags: TAGS.filter(() => chance(0.5)), collectionIds: ['c0', 'c1', 'c2'].filter(() => chance(0.4)) }));

function stackInput(): any {
  const n = int(0, 5), mixed = chance(0.15), incl = chance(0.4), rate = pick(RATES);
  const lines = Array.from({ length: n }, (_, i) => { const quantity = pick([0, 1, 1, 1, 2, 3, 7]);
    return { key: chance(0.01) ? 'l0' : 'l' + i, quantity, placedQuantity: pick([quantity, quantity, quantity + int(0, 3), int(0, 5)]), unitListPrice: chance(0.004) ? -5 : price(),
      priceIncludesTax: mixed ? chance(0.5) : incl, taxRateBps: mixed ? pick(RATES) : rate,
      ...(chance(0.15) ? { priorAdjustments: Array.from({ length: int(0, 2) }, () => ({ amount: -int(0, 60), kind: pick(['item', 'order', 'order']), ...(chance(0.3) ? { promotionId: pick(['promo0', 'old']) } : {}), ...(chance(0.3) ? { units: Array(quantity).fill(0) } : {}) })) } : {}) }; });
  const promotions = Array.from({ length: int(0, 4) }, (_, i) => { const kind = pick(['percentage', 'percentage', 'fixed', 'fixed', 'free_shipping', 'account_credit']);
    return { id: 'promo' + (chance(0.01) ? 0 : i), code: kind === 'account_credit' ? pick(CODES) : chance(0.4) ? null : pick(CODES), kind, scope: kind === 'account_credit' && !chance(0.02) ? 'order' : pick(['order', 'order', 'line']),
      value: kind === 'percentage' ? pick([5, 10, 15, 25, 33, 50, 100, 0, 101, 12.5]) : price(), priority: int(-1, 2), sequence: i, freeShipping: chance(0.15), conditions: conditions(),
      ...(kind === 'account_credit' && !chance(0.02) ? { credit: { accountId: 'acct' + i, availableCents: pick([0, 1, 50, 1000, 99999, price()]) } } : {}) }; });
  const retained = chance(0.12); let shipping = pick([0, 500, 799, 1295, price()]); let retainedShipping: any;
  if (retained) { const mode = pick(['keep', 'revalidate-promotions', 'recalculate-keep-promotions']);
    const sl = Array.from({ length: int(1, 2) }, (_, i) => { const net = int(-200, 2000); return { sourceId: chance(0.03) ? '' : 's' + i, net, gross: net + int(0, 200) }; });
    shipping = sl.reduce((a, l) => a + l.net, 0) + (chance(0.03) ? 1 : 0);
    retainedShipping = { sourceDigest: chance(0.03) ? 'zz' : hex(), mode, lines: sl, ...(mode === 'recalculate-keep-promotions' && !chance(0.05) ? { repricedBasis: sl.map(l => ({ sourceId: l.sourceId, amount: l.net, includesTax: chance(0.5), taxRateBps: pick(RATES) })) } : {}),
      ...(chance(0.3) ? { carriers: sl.map((l, i) => ({ sourceId: l.sourceId, methodCode: pick([null, 'ups']), lineKeys: i === 0 ? lines.map(x => x.key) : [] })) } : {}) }; }
  return { lines, promotions, couponCodes: [...CODES].filter(() => chance(0.45)), phase: chance(0.005) ? 'Bad' : pick(['AddingItems', 'ArrangingPayment', 'PaymentSettled']), currency: chance(0.005) ? 'usd' : 'USD', pricesIncludeTax: incl,
    shipping, shippingTaxRateBps: pick(RATES), shippingIncludesTax: chance(0.4), couponContext: { activeVerifications: chance(0.5) ? ['MILITARY'] : [], ...(chance(0.8) ? { items: items() } : {}) },
    ...(chance(0.3) ? { pointsDiscount: price() } : {}), ...(retainedShipping ? { retainedShipping } : {}),
    ...(chance(0.25) ? { adjustments: Array.from({ length: int(0, 3) }, (_, i) => { const amount = int(-900, 900);
      return { ...(chance(0.5) ? { label: 'Fee <&>  ' } : {}), amount, ...(chance(0.6) ? { taxable: chance(0.6) } : {}), ...(chance(0.2) ? { sourceSurcharge: { sourceId: 'x' + (chance(0.1) ? 0 : i), sourceDigest: hex(), net: amount, gross: amount + int(0, 90) } } : {}) }; }) } : {}) };
}
function totalsInput(): any {
  return { lines: Array.from({ length: int(0, 5) }, () => ({ unitPrice: price(), quantity: int(0, 5) })), shipping: pick([0, 500, price()]), taxRate: pick(RATES), shippingTaxable: chance(0.5), taxInclusive: chance(0.4),
    ...(chance(0.3) ? { shippingTaxRate: pick(RATES), ...(chance(0.5) ? { shippingTaxInclusive: chance(0.5) } : {}) } : {}),
    promotion: chance(0.3) ? null : { type: pick(['percentage', 'fixed', 'free_shipping']), value: pick([0, 10, 33, 50, 100, 150, price()]), freeShipping: chance(0.2) },
    ...(chance(0.3) ? { pointsDiscount: price() } : {}), ...(chance(0.3) ? { adjustments: Array.from({ length: int(0, 2) }, () => ({ amount: int(-500, 500), taxable: chance(0.5) })) } : {}) };
}
const run = (f: () => unknown) => { try { return { out: f() }; } catch (e) { return { error: (e as Error).message, ...((e as any).code ? { code: (e as any).code } : {}) }; } };
it('writes the corpus', () => {
  const n = Number(process.env.FUZZ_N ?? 20000), rows: string[] = [];
  let errors = 0;
  for (let i = 0; i < n; i++) {
    const a = stackInput(), r = run(() => calculatePromotionStack(a)); if ('error' in r) errors++;
    rows.push(JSON.stringify({ kind: 'stack', in: a, ...r }));
    if (i % 2 === 0) { const b = totalsInput(); rows.push(JSON.stringify({ kind: 'totals', in: b, ...run(() => calculateOrderTotals(b)) })); }
    if (i % 4 === 0) { const c = { conditions: conditions(), ctx: { subtotal: int(0, 30000), activeVerifications: chance(0.5) ? ['MILITARY'] : [], ...(chance(0.8) ? { items: items() } : {}) } };
      rows.push(JSON.stringify({ kind: 'conditions', in: c, out: evaluatePromotionConditions(c.conditions, c.ctx as any).reason ?? '' })); }
    if (i % 20 === 0) { const z = { zones: Array.from({ length: int(0, 4) }, () => ({ countries: ['US', ' ca ', 'gb', 'DE'].filter(() => chance(0.5)), rate: int(0, 2500), priority: int(0, 2) })), country: pick(['us', 'CA ', 'GB', '', 'FR']), fallback: 500 };
      rows.push(JSON.stringify({ kind: 'tax', in: z, out: resolveTaxRate(z.zones, z.country, z.fallback) })); }
  }
  writeFileSync(process.env.FUZZ_OUT!, rows.join('\n') + '\n'); console.log(`rows ${rows.length}, stack errors ${errors}/${n}`);
});
