/** Differential corpus for gift cards, unit prices and loyalty points. */
import { it } from 'vitest';
import { applyGiftCard } from '../src/money/gift-card.js';
import { selectUnitPrice, variantPriceRuleFromConfig } from '../src/money/pricing.js';
import * as loyalty from '../src/money/loyalty.js';
import { N, chance, corrupt, int, paths, pick, price, replacements, uuid, writer } from './fuzz-lib.js';

const day = 86_400_000, at = (n: number) => new Date(Date.UTC(2026, 0, 1) + n * day + int(0, 2)), iso = (d: Date | null) => d && d.toISOString();
const DATES = ['2026-01-01T00:00:00Z', '2024-02-29T23:59:59.123456Z', '2023-02-29T00:00:00Z', '2026-04-31T00:00:00Z', '2026-01-01T00:00Z', '2026-01-01', '2026-01-01T00:00:00+01:00', '2026-01-01T24:00:00Z', '2026-01-01T00:00:00.Z', '1900-02-29T00:00:00Z', '2000-02-29T00:00:00Z', '٢٠٢٦-01-01T00:00:00Z', ' 2026-01-01T00:00:00Z'];
const settings = (): any => ({ enabled: chance(0.9), earnRatePerDollar: int(0, 20), pointsPerDollarOff: pick([1, 3, 7, 10, 100, 999]), minRedeemPoints: pick([0, 0, 50, 1000]), maxRedeemPercentOfSubtotal: pick([null, 1, 33, 50, 100]), expiryDays: pick([null, 30]),
  ...(chance(0.5) ? { reviewBonusPoints: int(0, 50), reviewBonusVerifiedOnly: chance(0.5) } : {}), ...(chance(0.4) ? { signupBonusPoints: 5, signupBonusSince: pick([null, ...DATES]) } : {}), ...(chance(0.4) ? { productMultipliers: Array.from({ length: int(0, 3) }, () => ({ productId: uuid(), multiplier: pick([1, 2, 1.5, 100, 2.25]) })) } : {}) });
it('writes the corpus', () => {
  const w = writer(), n = N(20000);
  for (let i = 0; i < n; i++) {
    { const now = at(5), card = { balance: pick([0, -5, 100, price()]), enabled: chance(0.9), expiresAt: pick([null, at(5), at(4), at(6), new Date(now)]) }, due = pick([0, -3, 100, card.balance, price()]);
      w.row('giftcard', { card: { ...card, expiresAt: iso(card.expiresAt) }, due, now: iso(now) }, { out: applyGiftCard(card, due, now) }); }
    { const v = { price: price(), salePrice: pick([null, 0, -1, price()]), isPreOrder: chance(0.5), preOrderPrice: pick([null, 0, -7, price()]) }, config = pick([null, {}, [], 'x', 5, { pricing: null }, { pricing: 'sale' }, { pricing: { variantRule: pick(['sale', 'preorder', 'SALE', 1, null, ['sale']]) } }]);
      const rule = variantPriceRuleFromConfig(config); w.row('unitprice', { v, config }, { out: { rule, price: selectUnitPrice(v, rule) } }); }
    { const s = settings(); let config: any = { loyalty: s };
      if (chance(0.6)) { const p = pick(paths(config)), value = p.reduce((v: any, k) => v[k], config); config = corrupt(config, p, pick([...replacements(value), 10000, 10001, 1e6, 1e6 + 1, 36501, 101, 0.5])); } else if (chance(0.1)) config = pick([null, 'x', [], {}, { loyalty: null }, { loyalty: 'on' }, { loyalty: [1] }]);
      w.row('settings', config, { out: loyalty.loyaltySettingsFromConfig(config) }); }
    { const s = { ...loyalty.DEFAULT_LOYALTY_SETTINGS, ...settings(), signupBonusSince: null }, input = { settings: s, requestedPoints: pick([0, -1, int(1, 3000), int(1, 90000000)]), availablePoints: pick([0, -4, int(1, 5000), 100000000]), discountableCents: pick([0, -9, price()]) };
      w.row('plan', input, { out: loyalty.planRedemption(input) }); }
    { const a = pick([0, -1, price(), int(0, 2147483647)]), b = pick([0, -1, int(1, 1000), 10000, 1000000]), c = pick([0, -5, price(), a]);
      w.row('points', { a, b, c }, { out: [loyalty.pointsEarned(a, b), loyalty.pointsToCents(a, b), loyalty.centsToPoints(a, b), loyalty.proportionalTarget(b, a, c), loyalty.proportionalTarget(c, b, a)] }); }
    { const input = { subtotal: price(), discountTotal: pick([0, price(), int(0, 500)]), taxRate: pick([0, -1, 875, 2000, 1]), taxInclusive: chance(0.6) }; w.row('earnable', input, { out: loyalty.earnableCents(input) }); }
    { const ids = [uuid(), uuid(), uuid()], input = { lines: Array.from({ length: int(0, 4) }, () => ({ productId: chance(0.3) ? pick(ids).toUpperCase() : pick(ids), cents: pick([0, -4, price()]) })), subtotal: pick([0, -1, price(), price()]), earnableCents: pick([0, price()]), earnRatePerDollar: int(0, 9), multipliers: Array.from({ length: int(0, 4) }, () => ({ productId: pick(ids), multiplier: pick([1, 0.5, 2, 1.1, 1.7, 2.25, 100]) })) };
      w.row('multiplier', input, { out: loyalty.multiplierBonusPoints(input) }); }
    { const entries = Array.from({ length: int(0, 9) }, (_, k) => ({ kind: pick(['earn', 'redeem', 'expire', 'adjust']), points: pick([0, int(1, 100), int(-120, -1)]), expiresAt: pick([null, at(int(0, 8))]), createdAt: at(k) })), now = at(int(0, 10));
      w.row('expired', { entries: entries.map(e => ({ ...e, expiresAt: iso(e.expiresAt), createdAt: iso(e.createdAt) })), now: iso(now) }, { out: loyalty.unpostedExpiredPoints(entries, now) }); }
  }
  w.end();
}, 600000);
