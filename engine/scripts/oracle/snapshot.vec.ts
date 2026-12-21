/** Differential corpus for pricing snapshots: built by the real functions, then corrupted one field at a time. */
import { it } from 'vitest';
import { calculatePromotionStack, type StackInput } from '../src/money/promotion-stack.js';
import { buildOrderPricingSnapshot, readOrderPricingSnapshot } from '../src/money/pricing-snapshot.js';
import { rehash } from './forge-lib.js';
import { N, RATES, chance, corrupt, hex, int, paths, pick, price, replacements, rnd, run, uuid, writer } from './fuzz-lib.js';

const CODES = ['SAVE10', 'Été', 'ΟΔΟΣ', 'VIP', ' VIP ', 'credit-1', 'X'];
function stackInput(): StackInput {
  const n = int(0, 4), incl = chance(0.4), rate = pick(RATES), mixed = chance(0.15);
  const lines: any[] = Array.from({ length: n }, (_, i) => { const quantity = pick([0, 1, 1, 2, 3, 5]);
    return { key: 'l' + i, quantity, placedQuantity: pick([quantity, quantity, quantity + int(0, 2)]), unitListPrice: price(), priceIncludesTax: mixed ? chance(0.5) : incl, taxRateBps: mixed ? pick(RATES) : rate,
      ...(chance(0.15) ? { priorAdjustments: Array.from({ length: int(0, 2) }, () => ({ amount: chance(0.7) ? 0 : -int(0, 9), kind: 'item' })).map(a => chance(0.5) && quantity ? { ...a, units: [a.amount, ...Array(quantity - 1).fill(0)] } : a) } : {}) }; });
  const promotions: any[] = Array.from({ length: int(0, 3) }, (_, i) => { const kind = pick(['percentage', 'fixed', 'free_shipping', 'account_credit', 'account_credit']);
    return { id: uuid(), code: kind === 'account_credit' ? CODES[i]! : chance(0.6) ? null : CODES[i]!, kind, scope: kind === 'account_credit' ? 'order' : pick(['order', 'line']), value: kind === 'percentage' ? pick([5, 10, 33, 50, 100]) : price(),
      priority: int(-1, 2), sequence: i, freeShipping: chance(0.15), conditions: null, ...(kind === 'account_credit' ? { credit: { accountId: uuid(), availableCents: pick([1, 50, 1000, 99999, price()]) } } : {}) }; });
  let shipping = pick([0, 500, 799, price()]), retainedShipping: any;
  if (chance(0.35)) { const mode = pick(['keep', 'revalidate-promotions', 'recalculate-keep-promotions']);
    const sl = Array.from({ length: int(1, 2) }, (_, i) => { const net = int(-200, 2000); return { sourceId: 's' + i, net, gross: net + int(0, 200) }; });
    shipping = sl.reduce((a, l) => a + l.net, 0);
    retainedShipping = { sourceDigest: hex(), mode, lines: sl, ...(mode === 'recalculate-keep-promotions' || mode !== 'keep' && chance(0.3) ? { repricedBasis: sl.map(l => ({ sourceId: l.sourceId, amount: l.net, includesTax: chance(0.5), taxRateBps: pick(RATES) })) } : {}),
      ...(chance(0.5) ? { carriers: sl.map((l, i) => ({ sourceId: l.sourceId, methodCode: pick([null, 'ups']), lineKeys: i === 0 ? lines.map(x => x.key) : [] })) } : {}) }; }
  return { lines, promotions, couponCodes: CODES.filter(() => chance(0.7)), phase: pick(['AddingItems', 'PaymentSettled']), currency: 'USD', pricesIncludeTax: incl, shipping, shippingTaxRateBps: pick(RATES), shippingIncludesTax: chance(0.4),
    couponContext: { activeVerifications: [] }, ...(chance(0.3) ? { pointsDiscount: price() } : {}), ...(retainedShipping ? { retainedShipping } : {}),
    ...(chance(0.3) ? { adjustments: Array.from({ length: int(0, 2) }, (_, i) => { const amount = int(-900, 900); return { ...(chance(0.5) ? { label: 'Fee <&> ' } : {}), amount, ...(chance(0.6) ? { taxable: chance(0.6) } : {}),
      ...(chance(0.4) ? { sourceSurcharge: { sourceId: 'x' + i, sourceDigest: hex(), net: amount, gross: amount + int(0, 90) } } : {}) }; }) } : {}) } as StackInput;
}
it('writes the corpus', () => {
  const w = writer(), want = N(30000); let rows = 0;
  const read = (raw: any, context: any, kind = 'read') => { const text = JSON.stringify(raw), r: any = run(() => readOrderPricingSnapshot(raw, context)); if ('out' in r) r.out = JSON.stringify(r.out) === text ? 'same' : JSON.stringify(r.out); w.row(kind, { raw, context }, r); rows++; };
  while (rows < want) {
    const input = stackInput(); let result; try { result = calculatePromotionStack(input); } catch { continue; }
    const ids = new Map(input.lines.map(l => [l.key, uuid()]));
    const badIds = new Map(ids); if (chance(0.3) && ids.size) pick([() => badIds.delete('l0'), () => badIds.set('l0', 'nope'), () => { badIds.delete('l0'); badIds.set('zz', uuid()); }, () => { if (ids.size > 1) badIds.set('l0', ids.get('l1')!); }])();
    const tampered = structuredClone(result) as any; if (chance(0.1)) pick([() => { tampered.quoteHash = hex(); }, () => { tampered.taxTotal++; }, () => { tampered.lineSnapshots.pop(); }])();
    w.row('build', { input, result: tampered, ids: Object.fromEntries(badIds) }, run(() => buildOrderPricingSnapshot(input, tampered, badIds))); rows++;
    let snap: any; try { snap = buildOrderPricingSnapshot(input, result, ids); } catch { continue; }
    const context: any = { currency: 'USD', orderLines: snap.lines.map((l: any) => ({ id: l.orderLineId, quantity: l.quantity })), mode: 'settlement' };
    const totals = Object.fromEntries(['subtotal', 'discountTotal', 'shippingTotal', 'taxTotal', 'grandTotal', 'pointsDiscount'].map(k => [k, snap.totals[k]]));
    read(JSON.parse(JSON.stringify(snap)), { ...context, totals }, 'genuine');
    read(snap, { ...context, mode: 'refund', orderLines: context.orderLines.map((l: any) => ({ ...l, quantity: Math.max(0, l.quantity - int(-1, 2)) })) });
    read(snap, { ...context, orderLines: context.orderLines.map((l: any) => ({ ...l, quantity: l.quantity + int(0, 1) })), currency: pick(['USD', 'USD', 'EUR']) });
    read(snap, { ...context, orderLines: pick([[], [...context.orderLines].reverse(), [...context.orderLines, ...context.orderLines], [...context.orderLines, { id: uuid(), quantity: 1 }], context.orderLines.map((l: any) => ({ ...l, id: uuid() }))]) });
    read(snap, { ...context, totals: { ...totals, [pick(Object.keys(totals))]: 7 } });
    for (const raw of [null, 5, 'x', [], {}, { version: 2 }]) if (chance(0.02)) read(raw, context);
    // One snapshot in twenty has every field replaced with every value; the others are sampled.
    const full = chance(Number(process.env.FUZZ_FULL ?? 0.05));
    for (const p of paths(snap)) { const value = p.reduce((v: any, k) => v[k], snap);
      for (const r of replacements(value)) { if (!full && rnd() > 0.01) continue; const bad = corrupt(snap, p, r); read(bad, context);
        if (p[0] !== 'quoteHash') { const again = structuredClone(bad); try { rehash(again); } catch { continue; } if (JSON.stringify(again) !== JSON.stringify(bad)) read(again, context); } } }
  }
  w.end();
}, 600000);
