/** Forgeries for the oracles: a stored value changed in one place and every hash over it made right again. */
import { promotionQuoteHash } from '../src/money/pricing-snapshot.js';
import { currentCreditPricingHash } from '../src/money/current-credit-pricing.js';
import { creditReturnSnapshotDigest as digest } from '../src/account-credit/edit-funding.js';
import { orderEditStoredFingerprint as fingerprint } from '../src/orders/order-edit-stack.js';
import { chance, corrupt, paths, pick, replacements } from './fuzz-lib.js';

/** The hash the reader will compute, so a corruption can get past the last check and meet every other one. */
export function rehash(snap: any) {
  const input: any = { lines: snap.lines.map(({ orderLineId: _i, proratedUnitPriceWithTax: _u, lineNet: _n, lineGross: _g, ...l }: any) => l), promotions: snap.applied.map((e: any) => ({ id: e.promotionId, scope: e.scope, priority: e.priority, sequence: e.sequence })),
    couponCodes: snap.couponCodes, currency: snap.currency, pricesIncludeTax: snap.pricesIncludeTax, shipping: snap.shippingBasis.amount, shippingTaxRateBps: snap.shippingBasis.taxRateBps, shippingIncludesTax: snap.shippingBasis.includesTax,
    ...(snap.retainedShipping ? { retainedShipping: snap.retainedShipping } : {}), pointsDiscount: snap.pointsDiscount, adjustments: snap.adjustments };
  const result: any = { ...snap.totals, ...(snap.retainedShippingFinal ? { retainedShippingFinal: snap.retainedShippingFinal } : {}), pricingProfile: snap.pricingProfile,
    applied: snap.applied.map((e: any) => ({ ...e, lineAllocations: e.lineAllocations.map(({ orderLineId: _i, ...a }: any) => a) })),
    lineSnapshots: snap.lines.map((l: any) => ({ lineKey: l.key, quantity: l.quantity, proratedUnitPriceWithTax: l.proratedUnitPriceWithTax, lineNet: l.lineNet, lineGross: l.lineGross })),
    selectedCredit: snap.selectedCredit ? { ...snap.selectedCredit, allocation: Object.fromEntries(snap.lines.map((l: any) => [l.key, snap.selectedCredit.allocation[l.orderLineId]])) } : null };
  snap.quoteHash = promotionQuoteHash(input, result);
}

const FOCUS = ['creditUnitReturns', 'refunds', 'history', 'lineage', 'sourceCustody', 'accountSource', 'redemptionSource', 'lines', 'retainedShipping', 'activation', 'credit', 'legacyRefunds'];
const RAW = ['sourceRecord', 'sourcePromotionRecord', 'sourceOrderRecord', 'orderChannelRecord', 'allocation'], FORMAT = 'retained-pg-jsonb-text-v1';
/** The hash an object carries about itself: [field, value it should have]. */
function own(o: any): [string, string] | null {
  if (o.version === 1 && o.pricingProfile === 'captured-default-v1' && 'quoteHash' in o) { const copy = structuredClone(o); rehash(copy); return ['quoteHash', copy.quoteHash]; }
  if (o.pricingProfile === 'retained-credit-edit-v1' && 'quoteHash' in o) return ['quoteHash', currentCreditPricingHash(o)];
  if (o.format === FORMAT && 'sourceOrderRecord' in o) { const { sourceDigest: _d, ...payload } = o; return ['sourceDigest', fingerprint(payload)]; }
  if ('sourcePromotionRecord' in o) return ['sourceDigest', fingerprint({ format: FORMAT, account: o.sourceRecord, promotion: o.sourcePromotionRecord })];
  if ('operationalAllocation' in o && 'sourceRecord' in o) return ['sourceDigest', fingerprint({ format: FORMAT, transaction: o.sourceRecord })];
  if ('snapshotDigest' in o && 'requestDigest' in o) return ['requestDigest', digest({ version: o.version, redemptionId: o.redemptionId, snapshotDigest: o.snapshotDigest, lines: o.lines, ...(o.version === 2 ? { snapshotHash: o.snapshotHash } : {}) })];
  if ('legacyRefunds' in o && 'refundDigest' in o) return ['refundDigest', digest(o.legacyRefunds)];
  if (o.kind === 'vendure-retained-credit-v1' && 'captureDigest' in o) return ['captureDigest', digest({ ...o, captureDigest: undefined })];
  if ('proposalDigest' in o && 'activation' in o) { const { proposalDigest: _d, ...payload } = o; return ['proposalDigest', fingerprint(payload)]; }
  return null;
}
const isSnapshot = (o: any) => o && typeof o === 'object' && 'version' in o && ('quoteHash' in o || 'captureDigest' in o);
const at = (root: any, p: Array<string | number>) => p.reduce((v: any, k) => v?.[k], root);
/** Changes one field outside `fixed`, inside a retained record too, usually in every copy of the object that holds it. */
export function forge(base: any, fixed: string[] = []): any {
  const all = paths(base).filter(p => !fixed.includes(JSON.stringify(p))), raw = all.filter(p => RAW.includes(String(p.at(-1))) && typeof at(base, p) === 'string');
  // Aim at one kind of evidence first: snapshots hold most of the fields and would take almost every change.
  const word = pick(FOCUS), aimed = all.filter(p => p.includes(word));
  const p = aimed.length && chance(0.5) ? pick(aimed) : raw.length && chance(0.4) ? pick(raw) : pick(all), key = p.at(-1)!, value = at(base, p), holder = at(base, p.slice(0, -1));
  let next: unknown = pick(replacements(value)), inner: any;
  if (RAW.includes(String(key)) && typeof value === 'string' && chance(0.95)) { try { inner = JSON.parse(value); } catch { /* not JSON */ } if (inner && typeof inner === 'object' && paths(inner).length) { const q = pick(paths(inner)); next = JSON.stringify(corrupt(inner, q, pick(replacements(at(inner, q))))); } }
  const changed = corrupt(holder, [key], next); const shared = JSON.stringify(holder); // text with quotes cannot also match inside a retained record, where they are escaped
  let text = shared.includes('"') && chance(0.75) ? JSON.stringify(base).split(shared).join(JSON.stringify(changed)) : JSON.stringify(corrupt(base, p, next));
  let root = JSON.parse(text);
  const swap = (from: unknown, to: string) => { if (typeof from === 'string' && /^[0-9a-f]{64}$/.test(from) && from !== to) { text = text.split(from).join(to); root = JSON.parse(text); return true; } return false; };
  const objects = [[], ...paths(base)].filter(q => { const o = at(base, q); return o && typeof o === 'object' && !Array.isArray(o); }).sort((a, b) => b.length - a.length);
  const digests = new Map(objects.filter(q => isSnapshot(at(base, q))).map(q => [q, digest(at(base, q))]));
  for (let round = 0, moved = true; moved && round < 8; round++) { moved = false;
    for (const q of objects) { let o = at(root, q); if (!o || typeof o !== 'object') continue;
      let mine = null; try { mine = own(o); } catch { /* too broken to hash */ } if (mine && swap(o[mine[0]], mine[1])) { moved = true; o = at(root, q); }
      const old = digests.get(q); if (old && o && typeof o === 'object') { const now = digest(o); if (now !== old && swap(old, now)) moved = true; digests.set(q, now); } } }
  return root;
}
