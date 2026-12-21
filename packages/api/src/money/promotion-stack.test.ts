import { describe, expect, it } from 'vitest';
import { calculateOrderTotals } from './totals.js';
import { calculatePromotionStack, canonicalCouponCodes, prorateSigned, PromotionStackError, type ResolvedPromotion, type StackInput, type StackLine } from './promotion-stack.js';

const line = (patch: Partial<StackLine> = {}): StackLine => ({ key: 'SKU', quantity: 1, placedQuantity: 1,
  unitListPrice: 1000, priceIncludesTax: false, taxRateBps: 0, ...patch });
const promotion = (patch: Partial<ResolvedPromotion> = {}): ResolvedPromotion => ({
  id: 'promo', code: 'SAVE', kind: 'percentage', scope: 'order', value: 10, priority: 0, sequence: 0, freeShipping: false, conditions: [], ...patch,
});
const input = (patch: Partial<StackInput> = {}): StackInput => ({ lines: [line()], promotions: [promotion()], couponCodes: ['SAVE'],
  phase: 'AddingItems', currency: 'USD', pricesIncludeTax: false, shipping: 100, shippingTaxRateBps: 0,
  shippingIncludesTax: false, couponContext: { activeVerifications: [] }, ...patch });
const minimum = (amount: number, taxInclusive = false) => [{ code: 'minimum_order_amount', args: [{ name: 'amount', value: String(amount) }, { name: 'taxInclusive', value: String(taxInclusive) }] }];

describe('captured-default promotion stack', () => {
  it('keeps signed carrier adjustments on repricing & reapplies shipping actions only during revalidation', () => {
    const carriers=[{sourceId:'carrier',methodCode:'courier',lineKeys:['SKU']}];
    const repricedBasis=[{sourceId:'carrier',amount:50,includesTax:false,taxRateBps:1000}];
    const retainedShipping={sourceDigest:'a'.repeat(64),mode:'recalculate-keep-promotions' as const,
      lines:[{sourceId:'carrier',net:30,gross:33}],repricedBasis,carriers};
    const free=promotion({kind:'free_shipping',value:0,freeShipping:true});
    const kept=calculatePromotionStack(input({promotions:[free],shipping:30,retainedShipping}));
    expect(kept.shippingTotal).toBe(30);expect(kept.retainedShippingFinal).toEqual([{sourceId:'carrier',net:30,gross:33}]);
    expect(kept.applied).toEqual([]);
    const revalidated={...retainedShipping,mode:'revalidate-promotions' as const,lines:[{sourceId:'carrier',net:50,gross:55}]};
    expect(calculatePromotionStack(input({promotions:[],shipping:50,retainedShipping:revalidated})).shippingTotal).toBe(50);
    const waived=calculatePromotionStack(input({promotions:[free],shipping:50,retainedShipping:revalidated}));
    expect(waived.retainedShippingFinal).toEqual([{sourceId:'carrier',net:0,gross:0}]);
    expect(waived.applied[0]?.shippingAdjustment).toEqual({net:-50,gross:-55});
    for (const lineKeys of [['unknown'],['SKU','SKU']]) expect(()=>calculatePromotionStack(input({shipping:30,
      retainedShipping:{...retainedShipping,carriers:[{...carriers[0]!,lineKeys}]}}))).toThrow('membership');
  });
  it('preserves exact shipping tax pairs, including zero net with nonzero gross', () => {
    const retainedShipping = { sourceDigest: 'a'.repeat(64), mode: 'keep' as const,
      lines: [{ sourceId: 'shipping', net: 0, gross: 1 }] };
    const kept = calculatePromotionStack(input({ promotions: [promotion({ kind: 'free_shipping' })], shipping: 0, retainedShipping }));
    expect(kept.retainedShippingFinal).toEqual(retainedShipping.lines);
    expect(kept.taxTotal).toBe(1); expect(kept.grandTotal).toBe(1001);
    const waived = calculatePromotionStack(input({ promotions: [promotion({ kind: 'free_shipping' })], shipping: 0,
      retainedShipping: { ...retainedShipping, mode: 'revalidate-promotions' } }));
    expect(waived.retainedShippingFinal).toEqual([{ sourceId: 'shipping', net: 0, gross: 0 }]);
    expect(waived.applied[0]!.shippingAdjustment).toEqual({ net: 0, gross: -1 });
    expect(waived.grandTotal).toBe(1000);
  });

  it('adds independent source surcharge tax & preserves signed source totals', () => {
    const result = calculatePromotionStack(input({ lines: [line({ unitListPrice: 1 })], promotions: [], shipping: 0,
      pricesIncludeTax: true, adjustments: [{ amount: -5, sourceSurcharge: { sourceId: 'charge', sourceDigest: 'b'.repeat(64), net: -5, gross: -7 } }] }));
    expect(result.taxTotal).toBe(-2); expect(result.grandTotal).toBe(-6);
    const scalar = calculatePromotionStack(input({ lines: [line({ unitListPrice: 1 })], promotions: [], shipping: 0,
      adjustments: [{ amount: -5 }] }));
    expect(scalar.grandTotal).toBe(0);
  });
  it('rounds negative order action before negation; legacy singleton keeps positive rounding', () => {
    expect(calculatePromotionStack(input({ lines: [line({ unitListPrice: 101 })], promotions: [promotion({ value: 50 })] })).discountTotal).toBe(50);
    expect(calculateOrderTotals({ lines: [{ unitPrice: 101, quantity: 1 }], shipping: 0, taxRate: 0, promotion: { type: 'percentage', value: 50 } }).discountTotal).toBe(51);
  });

  it('signed proration conserves cents & resolves ties by input order', () => {
    expect(prorateSigned([1, 1], -1)).toEqual([0, -1]);
    expect(prorateSigned([1, 1, 1], -101)).toEqual([-33, -34, -34]);
    expect(prorateSigned([0, 0], -1)).toEqual([0, -1]);
    expect(prorateSigned([1, 1], 1)).toEqual([1, 0]);
  });

  it('stacks all automatic & explicit promotions by priority, independently of coupon insertion order', () => {
    const result = calculatePromotionStack(input({ couponCodes: ['SECOND', 'FIRST', 'first'], promotions: [
      promotion({ id: 'second', code: 'SECOND', kind: 'fixed', value: 100, priority: 2, sequence: 2 }),
      promotion({ id: 'automatic', code: null, value: 10, priority: 0, sequence: 0 }),
      promotion({ id: 'first', code: 'FIRST', value: 50, priority: 1, sequence: 1 }),
    ] }));
    expect(result.applied.map(entry => [entry.promotionId, entry.amount])).toEqual([['automatic', -100], ['first', -450], ['second', -100]]);
    expect(result.coupons.map(status => status.code)).toEqual(['SECOND', 'FIRST']);
    expect(result.grandTotal).toBe(450);
  });

  it('re-tests later order actions against current discounted merchandise; an accepted discount keeps its free shipping (#447)', () => {
    const result = calculatePromotionStack(input({ promotions: [
      promotion({ id: 'first', value: 50 }),
      promotion({ id: 'minimum', code: null, value: 10, priority: 1, conditions: minimum(600) }),
      promotion({ id: 'combined', code: null, kind: 'fixed', value: 100, priority: 2, freeShipping: true, conditions: minimum(500) }),
    ] }));
    expect(result.applied.map(entry => entry.promotionId)).toEqual(['first', 'combined']);
    expect(result.discountTotal).toBe(600);
    // 'combined' met its minimum when its discount applied; that discount does not then cost it the shipping waiver.
    expect(result.shippingTotal).toBe(0);
  });

  it('a 100% off coupon with free shipping and a minimum ships free; a combined promotion that never applied waives nothing (#447)', () => {
    const everything = calculatePromotionStack(input({ promotions: [promotion({ value: 100, freeShipping: true, conditions: minimum(100) })] }));
    expect(everything).toMatchObject({ discountTotal: 1000, shippingTotal: 0, grandTotal: 0 });
    const short = calculatePromotionStack(input({ promotions: [promotion({ value: 100, freeShipping: true, conditions: minimum(5000) })] }));
    expect(short).toMatchObject({ discountTotal: 0, shippingTotal: 100 });
    // A shipping-only promotion still tests its minimum against the discounted merchandise.
    const shippingOnly = calculatePromotionStack(input({ promotions: [promotion({ id: 'half', value: 50 }),
      promotion({ id: 'ship', code: null, kind: 'free_shipping', value: 0, priority: 1, conditions: minimum(600) })] }));
    expect(shippingOnly.shippingTotal).toBe(100);
  });

  it('selects condition net/gross basis independently from channel discount basis', () => {
    const result = calculatePromotionStack(input({ lines: [line({ taxRateBps: 1000 })],
      promotions: [promotion({ value: 50, conditions: minimum(1050, true) })] }));
    expect(result.discountTotal).toBe(500);
    expect(result.taxTotal).toBe(50);
    expect(result.grandTotal).toBe(650);
    expect(calculatePromotionStack(input({ lines: [line({ taxRateBps: 1000 })], promotions: [promotion({ conditions: minimum(1050) })] })).discountTotal).toBe(0);
  });

  it('keeps rounded gross refund UNIT distinct from rounded gross LINE', () => {
    const result = calculatePromotionStack(input({ lines: [line({ unitListPrice: 1, quantity: 2, placedQuantity: 2, taxRateBps: 5000 })], promotions: [], couponCodes: [] }));
    expect(result.lineSnapshots).toEqual([{ lineKey: 'SKU', quantity: 2, proratedUnitPriceWithTax: 2, lineNet: 2, lineGross: 3,
      sourceAdjustmentTotal: 0, sourceAdjustmentDivisor: 2 }]);
    expect(result.taxTotal).toBe(1);
  });

  it('caps credit at merchandise after earlier ordinary discounts & preserves signed per-unit provenance', () => {
    const result = calculatePromotionStack(input({ lines: [line({ unitListPrice: 1, quantity: 2, placedQuantity: 2 })], couponCodes: ['CREDIT'], promotions: [
      promotion({ id: 'ordinary', code: null, kind: 'fixed', value: 1 }),
      promotion({ id: 'credit', code: 'CREDIT', kind: 'account_credit', value: 0, priority: 1, sequence: 1, credit: { accountId: 'account', availableCents: 500 } }),
    ] }));
    expect(result.selectedCredit).toEqual({ accountId: 'account', promotionId: 'credit', appliedAmount: 1, allocation: { SKU: [0, 1] } });
    expect(result.applied[1]?.lineAllocations[0]?.units).toEqual([0, -1]);
    expect(result.grandTotal).toBe(100);
    expect(result.coupons[0]).toMatchObject({ appliedAmount: 1, availableAmount: 500, remainingAmount: 499 });
  });

  it('distributes across current gross line weights then equal line units', () => {
    const result = calculatePromotionStack(input({ lines: [line({ key: 'untaxed', unitListPrice: 100 }), line({ key: 'taxed', unitListPrice: 100, taxRateBps: 10000 })],
      promotions: [promotion({ kind: 'fixed', value: 3 })] }));
    expect(result.applied[0]?.lineAllocations.map(allocation => allocation.amount)).toEqual([-1, -2]);
  });

  it('retains source requested/clamped facts while projecting effective reduced-quantity discounts', () => {
    const result = calculatePromotionStack(input({ lines: [line({ quantity: 1, placedQuantity: 2 })] }));
    expect(result.lineSnapshots[0]?.lineNet).toBe(950);
    expect(result.discountTotal).toBe(50);
    expect(result.applied[0]).toMatchObject({ requestedAmount: -100, amount: -50, lineAllocations: [{ amount: -50, units: [-50],
      sourceAdjustmentAmount: -100, sourceUnits: [-100], sourceDiscountAmount: -50, sourceDiscountAmountWithTax: -50 }] });
  });

  it('caps distributed source shares per line & preserves original pre-cap vectors', () => {
    const result = calculatePromotionStack(input({ lines: [line({ key: 'untaxed', unitListPrice: 100 }), line({ key: 'taxed', unitListPrice: 100, taxRateBps: 10000 })],
      promotions: [promotion({ kind: 'fixed', value: 200 })] }));
    expect(result.lineSnapshots.map(snapshot => snapshot.lineNet)).toEqual([33, 0]);
    expect(result.applied[0]).toMatchObject({ requestedAmount: -200, amount: -167, amountWithTax: -267 });
    expect(result.applied[0]?.lineAllocations.map(allocation => [allocation.sourceAdjustmentAmount, allocation.sourceUnits, allocation.amount, allocation.units])).toEqual([
      [-67, [-67], -67, [-67]], [-100, [-133], -100, [-100]],
    ]);
  });

  it('distinguishes source signed-rounded tax discount from rounded economic gross delta', () => {
    const result = calculatePromotionStack(input({ lines: [line({ unitListPrice: 1, taxRateBps: 5000 })], promotions: [promotion({ kind: 'fixed', value: 1 })] }));
    expect(result.applied[0]).toMatchObject({ amount: -1, amountWithTax: -2, lineAllocations: [{ sourceDiscountAmount: -1, sourceDiscountAmountWithTax: -1 }] });
  });

  it('refuses credit whose source debit or original settlement vectors cannot fund redemption', () => {
    const credit = promotion({ kind: 'account_credit', value: 0, credit: { accountId: 'account', availableCents: 100 } });
    try {
      calculatePromotionStack(input({ lines: [line({ unitListPrice: 101, quantity: 1, placedQuantity: 2, priorAdjustments: [{ amount: -1, kind: 'item' }] })],
        promotions: [{ ...credit, credit: { accountId: 'account', availableCents: 1 } }] }));
      throw new Error('Expected source amount refusal');
    } catch (error) { expect(error).toBeInstanceOf(PromotionStackError); expect((error as PromotionStackError).code).toBe('CREDIT_AMOUNT_CHANGED'); }
    expect(() => calculatePromotionStack(input({ lines: [line({ quantity: 1, placedQuantity: 2 })], promotions: [credit] }))).toThrow(/unit allocation/);
    expect(() => calculatePromotionStack(input({ lines: [line({ key: 'untaxed', unitListPrice: 100 }), line({ key: 'taxed', unitListPrice: 100, taxRateBps: 10000 })],
      promotions: [{ ...credit, credit: { accountId: 'account', availableCents: 200 } }] }))).toThrow(/does not match source debit/);
  });

  it('uses max placed/current quantity divisor & ignores prior adjustments on zero-quantity lines', () => {
    const result = calculatePromotionStack(input({ lines: [line({ quantity: 1, placedQuantity: 2, priorAdjustments: [{ amount: -100, kind: 'item' }] }),
      line({ key: 'cancelled', quantity: 0, placedQuantity: 3, priorAdjustments: [{ amount: -3000, kind: 'item' }] })], promotions: [], couponCodes: [] }));
    expect(result.lineSnapshots.map(snapshot => [snapshot.lineNet, snapshot.proratedUnitPriceWithTax])).toEqual([[950, 950], [0, 1000]]);
    expect(result.discountTotal).toBe(50);
  });

  it('does not trim generic coupon identities & refuses ambiguous code ownership', () => {
    expect(canonicalCouponCodes(['SAVE', 'save', ' SAVE '])).toEqual(['SAVE', ' SAVE ']);
    const result = calculatePromotionStack(input({ promotions: [promotion(), promotion({ id: 'duplicate', code: 'save' })] }));
    expect(result.discountTotal).toBe(0);
    expect(result.coupons[0]).toMatchObject({ applied: false, promotionId: null, reason: 'Ambiguous coupon code' });
  });

  it('hashes economics independent of phase/new line UUIDs/unspent available credit', () => {
    const credit = promotion({ kind: 'account_credit', value: 0, credit: { accountId: 'account', availableCents: 2000 } });
    const a = calculatePromotionStack(input({ promotions: [credit] }));
    const b = calculatePromotionStack(input({ phase: 'ArrangingPayment', lines: [line({ key: 'new-native-uuid' })],
      promotions: [{ ...credit, credit: { accountId: 'account', availableCents: 1000 } }] }));
    expect(a.quoteHash).toBe(b.quoteHash);
    expect(calculatePromotionStack(input({ lines: [line({ unitListPrice: 1001 })], promotions: [credit] })).quoteHash).not.toBe(a.quoteHash);
  });

  it('fails unsafe amounts, unknown conditions & duplicate retained current order actions closed', () => {
    expect(() => calculatePromotionStack(input({ lines: [line({ unitListPrice: Number.MAX_SAFE_INTEGER })] }))).toThrow();
    expect(() => calculatePromotionStack(input({ lines: [line({ priorAdjustments: [{ amount: -10, kind: 'order', promotionId: 'promo' }] })] }))).toThrow(/already present/);
    expect(calculatePromotionStack(input({ promotions: [promotion({ conditions: [{ code: 'unknown' }] })] })).discountTotal).toBe(0);
    expect(calculatePromotionStack(input({ promotions: [promotion({ conditions: { malformed: true } })] })).discountTotal).toBe(0);
  });

  it('#494: a credit code never makes a cart with nothing to pay for unpriceable', () => {
    const credit = promotion({ kind: 'account_credit', value: 0, credit: { accountId: 'account', availableCents: 2000 } });
    for (const lines of [[], [line({ quantity: 0 })], [line({ unitListPrice: 0 })]]) {
      const r = calculatePromotionStack(input({ lines, promotions: [credit] }));
      expect(r).toMatchObject({ selectedCredit: null, discountTotal: 0, applied: [], coupons: [{ applied: false, appliedAmount: 0, availableAmount: 2000, remainingAmount: 2000, reason: 'Nothing to apply this credit to' }] });
    }
    // An earlier promotion that already covers the goods leaves the credit untouched too.
    const free = promotion({ id: 'all', code: null, value: 100, priority: -1 });
    expect(calculatePromotionStack(input({ promotions: [free, credit] })).selectedCredit).toBeNull();
  });
});
