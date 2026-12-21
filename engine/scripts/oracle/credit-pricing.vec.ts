/**
 * Differential corpus for current credit pricing. Each base row holds the input of one call built from real edits, returns
 * and refunds; the rows after it repeat the call with one field of that input changed.
 */
import { createHash } from 'node:crypto';
import { it } from 'vitest';
import { orderEditStoredFingerprint } from '../src/orders/order-edit-stack.js';
import { buildEditStageProposal } from '../src/orders/edit-stage.js';
import { planEditCreditFunding, planCreditUnitReturn, originalCreditUnitId, creditReturnSnapshotDigest as digest } from '../src/account-credit/edit-funding.js';
import { calculatePromotionStack, type StackInput } from '../src/money/promotion-stack.js';
import { buildOrderPricingSnapshot } from '../src/money/pricing-snapshot.js';
import { buildCurrentCreditPricingSnapshot, currentCreditFundingTargets, currentCreditPricingHash, currentShippingSourceFacts, readCurrentOrderPricingSnapshot } from '../src/money/current-credit-pricing.js';
import { migrationId } from '../src/import/context.js';
import { vendureLineMoney } from '../src/import/vendure-money.js';
import { importedPricingBasis } from '../src/import/source-compatibility.js';
import { buildImportedCreditOrigin } from '../src/money/imported-credit-origin.js';
import { forge, rehash } from './forge-lib.js';
import { N, chance, corrupt, int, paths, pick, replacements, run, uuid, writer } from './fuzz-lib.js';

const RATES = [0, 0, 875, 1000, 2000, 5000];
const ops: Record<string, (i: any) => unknown> = {
  read: i => readCurrentOrderPricingSnapshot(i.raw, i.context),
  build: i => buildCurrentCreditPricingSnapshot(i),
  targets: i => currentCreditFundingTargets(i.ordinary, i.indexes, i.basis, i.producer, i.options),
  shipping: i => currentShippingSourceFacts(i.predecessor, i.evidence, i.sources, i.orderContext),
};
const json = (v: any) => JSON.parse(JSON.stringify(v));
const w = writer(); let rows = 0, bases = 0;
const sha = (v: unknown) => createHash('sha256').update(JSON.stringify(v)).digest('hex');
const shorten = (r: any) => 'out' in r ? { out: sha(r.out) } : r;
const mutations = Number(process.env.FUZZ_MUTATIONS ?? 15), forgeries = Number(process.env.FUZZ_FORGERIES ?? 5);
/** Arguments a typed caller cannot replace with another type. */
const CONTAINERS = ['["context"]', '["context","orderLines"]', '["sources"]', '["options"]', '["pricingSources"]'];
/** Emits the call, then variants of it; returns the real result so a scenario can continue. */
function call(op: string, input: any, extra: Array<[any, unknown]> = []): any {
  const base = json(input), id = bases++;
  w.row('base', { id, op, input: base }, {}); const real = run(() => ops[op]!(json(base)));
  w.row(op, { base: id }, 'out' in real ? { out: real.out } : real); rows++;
  const all = paths(base);
  for (let n = 0; n < mutations; n++) { const p = pick(all), value = p.reduce((v: any, k) => v[k], base), r = pick(replacements(value));
    w.row(op, { base: id, path: p, ...(r === undefined ? {} : { value: r }) }, shorten(run(() => ops[op]!(corrupt(base, p, r))))); rows++; }
  for (const [p, r] of extra) { w.row(op, { base: id, path: p, value: r }, shorten(run(() => ops[op]!(corrupt(base, p, r))))); rows++; }
  for (let n = 0; n < forgeries; n++) { const forged = forge(base, CONTAINERS), other = bases++; w.row('base', { id: other, op, forged: true, input: forged }, {}); w.row(op, { base: other }, run(() => ops[op]!(json(forged)))); rows++; }
  return 'out' in real ? real.out : null;
}
function snapshot(input: StackInput, ids: Map<string, string>) {
  const result = calculatePromotionStack(input);
  return { saved: buildOrderPricingSnapshot(input, result, ids), facts: Object.fromEntries(result.lineSnapshots.map(l => [ids.get(l.lineKey)!, { sourceAdjustmentTotal: l.sourceAdjustmentTotal!, sourceAdjustmentDivisor: l.sourceAdjustmentDivisor! }])) };
}
const withCode = (s: any) => { const c = { ...json(s), couponCodes: ['OTHER'] }; rehash(c); return c; };
const quantities = (s: any) => s.lines.map((l: any) => ({ id: l.orderLineId, quantity: l.quantity }));

function sourceRow(saved: any, predecessor: any, view: any, evidence: any, orderId: string) {
  const own = evidence.history.filter((r: any) => r.allocation && JSON.parse(r.allocation).editId === saved.lineage.editId);
  const requestDigest = own.length ? JSON.parse(own[0].allocation).requestDigest : '0'.repeat(64), postingKeys = own.map((r: any) => r.idempotencyKey), editId = saved.lineage.editId;
  const proposal = buildEditStageProposal({ editId, orderId, pricingSnapshot: saved, requestDigest, postingKeys, lineIds: Object.fromEntries(saved.lines.map((l: any) => [l.key, l.orderLineId])),
    activation: { unitIds: saved.unitIds, indexes: saved.originalUnitIndexes, predecessor: view, lineage: saved.lineage, origin: saved.origin, ordinary: saved.ordinary, ordinaryUnitFacts: saved.ordinaryUnitFacts },
    lines: saved.lines, couponCodes: saved.couponCodes, appliedPromotionIds: saved.ordinary.applied.map((p: any) => p.promotionId), fundingPlan: { requestDigest, postings: own }, requestFingerprint: orderEditStoredFingerprint({ editId }),
    previewAcceptanceHash: saved.quoteHash, beforeFingerprint: orderEditStoredFingerprint(predecessor), beforeLedgerPrefixDigest: orderEditStoredFingerprint(evidence.history),
    settlementRequirement: { type: 'none', currency: saved.currency, requiredTender: 0, requiredRefund: 0 }, stockReservationReceipt: { key: `order-edit:${editId}:stock`, positiveDeltas: [] } } as any);
  return { id: editId, orderId, before: { currentPricing: predecessor }, after: { activatedPricingSnapshot: saved, proposal },
    settlement: { phase: 'activated', type: 'none', status: 'settled', activationReceipt: { proposalDigest: proposal.proposalDigest, requestDigest, postingKeys, activatedSnapshotHash: digest(saved) } } };
}

/** One refund that freezes units of the current snapshot, with the restoration it posts when it settles. */
function refundUnits(view: any, evidence: any) {
  const line = pick(Object.keys(view.unitIds)), open = view.unitIds[line].map((_: any, p: number) => p).filter((p: number) => !view.consumedPositions[line].includes(p));
  if (!open.length) return;
  const positions = open.filter(() => chance(0.5)); if (!positions.length) positions.push(open[0]);
  const indexes = positions.map((p: number) => view.originalUnitIndexes[line][p]), economics = positions.map((p: number) => view.unitEconomics[line][p]), id = uuid(), state = pick(['Settled', 'Settled', 'Pending', 'Failed']);
  const version = chance(0.75) || !indexes.every((x: any) => x !== null) ? 2 : 1;
  const payload: any = { version, redemptionId: evidence.redemption.id, snapshotDigest: digest(view.snapshot), lines: [{ orderLineId: line, positions, originalIndexes: indexes, creditCents: positions.map((p: number) => view.liveAllocation[line][p]),
    ...(version === 2 ? { unitIds: positions.map((p: number) => view.unitIds[line][p]), unitEconomics: economics, ...(view.sourceCustody || chance(0.3) ? { presentUnitIds: positions.map((p: number) => view.unitIds[line][p]) } : {}) } : {}) }], ...(version === 2 ? { snapshotHash: view.quoteHash } : {}) };
  const refund = { id, state, metadata: { creditUnitReturns: { ...payload, requestDigest: digest(payload) } }, lines: [{ orderLineId: line, quantity: positions.length, amount: economics.reduce((n: number, e: any) => n + e.cashRefundGross, 0) }] };
  if (state === 'Settled') { const r: any = planCreditUnitReturn({ ...evidence, orderLineId: line, originalIndexes: indexes, operation: { kind: 'refund', id } }); if (r.ok && r.posting) evidence.history.push({ ...r.posting, id: uuid() }); }
  evidence.refunds.push(refund);
}
function manualReturn(view: any, evidence: any) {
  const line = pick(Object.keys(view.unitIds)), indexes = view.originalUnitIndexes[line].filter((i: any, p: number) => i !== null && !view.consumedPositions[line].includes(p)).slice(0, int(1, 2));
  if (!indexes.length) return;
  const r: any = planCreditUnitReturn({ ...evidence, orderLineId: line, originalIndexes: indexes, operation: { kind: 'manual_return', id: uuid() } });
  if (r.ok && r.posting) evidence.history.push({ ...r.posting, id: uuid() });
}

type Order = { orderId: string; inclusive: boolean; tax: number; lines: any[]; ids: Map<string, string>; shipping: number; shipTax: number; raw?: { digest: string; lines: any[]; final: any[]; charges: any[] } };
/** Random edits on top of a placement; every intermediate value comes from the real functions. */
function editChain(o: Order, origin: any, evidence: any, firstView: any, before: (row: any) => any) {
  let view = firstView; const sources: any[] = [];
  const context = (s: any, mode = 'settlement') => ({ currency: 'USD', orderLines: quantities(s), mode, creditEvidence: evidence, pricingSources: sources });
  for (let step = int(1, 3); step > 0; step--) {
    if (chance(0.3)) { const saved = json(evidence); refundUnits(view, evidence); const next = call('read', { raw: view.snapshot, context: context(view) }); if (next) view = next; else evidence = saved; }
    if (chance(0.15)) { manualReturn(view, evidence); const next = call('read', { raw: view.snapshot, context: context(view) }); if (next) view = next; }
    const editId = uuid(), indexes: any = {}, unitIds: any = {}; let births = 0;
    if (chance(0.25) && o.lines.length < 4) { const key = 'n' + o.lines.length; o.ids.set(key, uuid()); o.lines.push({ ...o.lines[0], key, quantity: 0, placedQuantity: 0, unitListPrice: int(0, 300) }); }
    for (const l of o.lines) { const id = o.ids.get(l.key)!, oldIds = view.unitIds[id] ?? [], oldIndexes = view.originalUnitIndexes[id] ?? [], consumed = view.consumedPositions[id] ?? [];
      let kept = oldIds.map((_: any, p: number) => p).filter((p: number) => consumed.includes(p) || !chance(0.12)); if (chance(0.2)) kept = kept.reverse();
      indexes[id] = kept.map((p: number) => oldIndexes[p]); unitIds[id] = kept.map((p: number) => oldIds[p]);
      for (let n = chance(0.3) || !kept.length ? int(1, 2) : 0; n > 0; n--) { indexes[id].push(null); unitIds[id].push(`edit:${editId}:${id}:${births++}`); }
      l.quantity = indexes[id].length; if (chance(0.25)) l.unitListPrice = Math.max(0, l.unitListPrice + int(-80, 60)); }
    if (chance(0.1)) { o.tax = pick(RATES); for (const l of o.lines) l.taxRateBps = o.tax; }
    let retained: any, shipping = o.shipping; const previous = view.snapshot.version === 2 ? view.snapshot.ordinary : 'kind' in view.snapshot ? null : view.snapshot;
    const promotions: any[] = chance(0.25) ? [{ id: uuid(), code: null, kind: 'fixed', scope: 'order', value: int(1, 40), priority: 0, sequence: 0, freeShipping: false, conditions: null }] : [];
    if (chance(0.5)) { const mode = pick(['keep', 'revalidate-promotions', 'recalculate-keep-promotions']); let facts: any = null; try { facts = currentShippingSourceFacts(view, evidence, sources); } catch { /* the call below reports it */ }
      if (facts) { const pairs = (basis: any[], adjustments: any = {}) => basis.map(b => { const amount = b.amount + (adjustments[b.sourceId] ?? 0), f = 1 + b.taxRateBps / 10000; return { sourceId: b.sourceId, net: Math.round(b.includesTax ? amount / f : amount), gross: Math.round(b.includesTax ? amount : amount * f) }; });
        const repriced = mode === 'recalculate-keep-promotions' || mode !== 'keep' && chance(0.3) ? facts.basis.map((b: any) => ({ ...b, amount: b.amount + int(0, 40), taxRateBps: pick(RATES) })) : undefined;
        const lines = mode === 'keep' ? previous?.retainedShippingFinal ?? pairs(facts.basis, facts.adjustments) : mode === 'revalidate-promotions' ? pairs(repriced ?? facts.basis) : pairs(repriced!, facts.adjustments);
        const keys = new Set(o.lines.map(l => l.key));
        retained = { sourceDigest: digest(view.snapshot), mode, lines, ...(repriced ? { repricedBasis: repriced } : {}), ...(chance(0.6) ? { carriers: facts.carriers.map((c: any) => ({ ...c, lineKeys: c.lineKeys.filter((k: string) => keys.has(k)) })) } : {}) };
        shipping = lines.reduce((n: number, l: any) => n + l.net, 0); if (chance(0.3)) promotions.push({ id: uuid(), code: null, kind: 'free_shipping', scope: 'order', value: 0, priority: 1, sequence: 1, freeShipping: true, conditions: [] }); } }
    if (o.raw && chance(0.25)) { const mode = pick(['keep', 'revalidate-promotions']); retained = { sourceDigest: o.raw.digest, mode, lines: mode === 'keep' ? o.raw.final : o.raw.lines }; shipping = retained.lines.reduce((n: number, l: any) => n + l.net, 0); }
    if (retained && chance(0.08)) pick([() => { retained.lines = retained.lines.map((l: any) => ({ ...l, gross: l.gross + 1 })); }, () => { if (retained.carriers?.[0]) retained.carriers[0].methodCode = 'other'; }, () => { if (retained.carriers?.[0]) retained.carriers[0].lineKeys = []; }, () => { retained.sourceDigest = '0'.repeat(64); },
      () => { retained = JSON.parse(JSON.stringify(retained).replaceAll(`"sourceId":"${retained.lines[0]?.sourceId}"`, '"sourceId":"zz"')); }])();
    const input: StackInput = { lines: json(o.lines), promotions, couponCodes: [], phase: 'PaymentSettled', currency: 'USD', pricesIncludeTax: o.inclusive, shipping, shippingTaxRateBps: retained ? 0 : o.shipTax, shippingIncludesTax: o.inclusive, couponContext: { activeVerifications: [] },
      ...(chance(0.2) ? { pointsDiscount: int(1, 30) } : {}), ...(o.raw?.charges.length && chance(0.6) ? { adjustments: o.raw.charges.map(c => ({ amount: c.net, sourceSurcharge: { ...c, sourceDigest: chance(0.9) ? o.raw!.digest : '1'.repeat(64) } })) } : chance(0.2) ? { adjustments: [{ amount: int(-60, 60), taxable: chance(0.5) }] } : {}), ...(retained ? { retainedShipping: retained } : {}) };
    let ordinary; try { ordinary = snapshot(input, o.ids); } catch { return; }
    const basis = origin.capture ? (origin.capture.pricesIncludeTax ? 'gross' : 'net') : origin.pricesIncludeTax ? 'gross' : 'net';
    const targets = call('targets', { ordinary: ordinary.saved, indexes, basis, producer: ordinary.facts, options: { consumedPositions: Object.fromEntries(Object.entries(unitIds).map(([l, u]: any) => [l, u.flatMap((id: string, p: number) => view.consumedSourceUnitIds.includes(id) ? [p] : [])])),
      ...(view.sourceCustody ? { sourceCustody: view.sourceCustody, liveDetachedAllocation: view.liveDetachedAllocation } : {}), consumedUnitIds: view.consumedSourceUnitIds } });
    if (!targets) return;
    const plan: any = planEditCreditFunding({ ...evidence, editId, lines: targets }); if (!plan.ok) return;
    if (chance(0.1)) { const wrong = pick([{ evidence }, { ordinary: origin.capture ? ordinary.saved : origin }, { couponCodes: [] }, { ordinary: withCode(ordinary.saved) }]); // edits a caller must not get through
      call('build', { origin, ordinary: ordinary.saved, ordinaryUnitFacts: ordinary.facts, couponCodes: ['CREDIT'], evidence, originalUnitIndexes: indexes, unitIds, predecessor: view, pricingSources: json(sources), lineage: { editId, predecessorSnapshotDigest: digest(view.snapshot), consumedUnitIds: view.consumedSourceUnitIds }, ...wrong });
      if ('ordinary' in wrong && wrong.ordinary !== ordinary.saved) call('targets', { ordinary: wrong.ordinary, indexes, basis, producer: ordinary.facts, options: {} }); }
    const after = { ...evidence, history: [...evidence.history, ...plan.postings.map((p: any) => ({ ...p, id: uuid() }))] };
    const build = { origin, ordinary: ordinary.saved, ordinaryUnitFacts: ordinary.facts, couponCodes: ['CREDIT'], evidence: after, originalUnitIndexes: indexes, unitIds,
      ...(step > 1 || view !== firstView || chance(0.6) ? { predecessor: view } : {}), pricingSources: json(sources), lineage: { editId, predecessorSnapshotDigest: digest(view.snapshot), consumedUnitIds: view.consumedSourceUnitIds } };
    const saved = call('build', build); if (!saved) return;
    evidence = after; const row = before(sourceRow(saved, view.snapshot, view, evidence, o.orderId)); sources.push(row);
    const forged = json(saved); const target = pick(paths(forged).filter(p => typeof p.reduce((v: any, k) => v[k], forged) === 'number')); const bad = corrupt(forged, target, target.reduce((v: any, k) => v[k], forged) + 1); bad.quoteHash = currentCreditPricingHash(bad);
    const badRow = before(sourceRow(bad, view.snapshot, view, evidence, o.orderId));
    call('read', { raw: bad, context: { ...context(saved), pricingSources: [...sources.slice(0, -1), badRow] } });
    if (saved.ordinary.retainedShipping) call('shipping', { predecessor: { ...view, snapshot: saved, lines: saved.lines }, evidence, sources });
    const next = call('read', { raw: saved, context: { ...context(saved), totals: saved.totals } }, [[['context', 'mode'], 'refund'], [['raw', 'quoteHash'], '0'.repeat(64)]]);
    if (!next) return; view = next;
    if (chance(0.3)) call('shipping', { predecessor: view, evidence, sources });
  }
}

function nativeScenario() {
  const orderId = uuid(), account = uuid(), promotion = uuid(), tax = pick(RATES), inclusive = chance(0.4), ids = new Map<string, string>();
  const lines = Array.from({ length: int(1, 2) }, (_, i) => { ids.set('k' + i, uuid()); const quantity = int(1, 3); return { key: 'k' + i, quantity, placedQuantity: quantity, unitListPrice: int(20, 400), priceIncludesTax: inclusive, taxRateBps: tax }; });
  const o: Order = { orderId, inclusive, tax, lines, ids, shipping: pick([0, 50, 333]), shipTax: pick(RATES) };
  const input: StackInput = { lines: json(lines), promotions: [{ id: promotion, code: 'CREDIT', kind: 'account_credit', scope: 'order', value: 0, priority: 0, sequence: 1, freeShipping: false, conditions: null, credit: { accountId: account, availableCents: int(1, 260) } }],
    couponCodes: ['CREDIT'], phase: 'PaymentSettled', currency: 'USD', pricesIncludeTax: inclusive, shipping: o.shipping, shippingTaxRateBps: o.shipTax, shippingIncludesTax: inclusive, couponContext: { activeVerifications: [] } };
  let origin: any; try { origin = snapshot(input, ids).saved; } catch { return; }
  const c = origin.selectedCredit, evidence: any = { redemption: { id: uuid(), orderId, accountCreditId: account, kind: 'REDEEM', status: 'POSTED', amount: c.appliedAmount, delta: -c.appliedAmount, operationalAllocation: c.allocation }, history: [], historyComplete: true, refunds: [], refundsComplete: true };
  if (chance(0.15)) { const [line, units] = pick(Object.entries(c.allocation) as Array<[string, number[]]>), q = int(1, units.length), amount = units.slice(0, q).reduce((a, b) => a + b, 0), refundId = chance(0.3) ? uuid() : null; // rows from before envelopes
    evidence.history.push({ id: 'legacy-1', idempotencyKey: 'legacy-key', orderId, accountCreditId: account, relatedTransactionId: evidence.redemption.id, orderLineId: line, refundId, kind: 'RESTORE', status: 'POSTED', quantity: q, amount, delta: amount, allocation: pick([null, '{"note":1}', '[]']), operationalAllocation: null }); }
  if (chance(0.2)) call('read', { raw: origin, context: { currency: 'USD', orderLines: quantities(origin), mode: 'settlement', totals: origin.totals } });
  const view = call('read', { raw: origin, context: { currency: 'USD', orderLines: quantities(origin), mode: 'settlement', creditEvidence: evidence, pricingSources: [] } });
  if (view) editChain(o, origin, evidence, view, row => row);
}

/** Orders without a credit: shipping ancestry through saved financial rows. */
function directShipping(imported?: { before: any; basis: any; order: any }) {
  const orderId = imported?.order.orderId ?? uuid(), ids: Map<string, string> = imported?.order.ids ?? new Map([['sku', uuid()], ['two', uuid()]]), rate = imported ? 0 : pick([0, 1000]);
  const lines: any[] = imported?.order.lines ?? [...ids.keys()].slice(0, int(1, 2)).map(key => ({ key, quantity: int(1, 3), placedQuantity: 3, unitListPrice: int(10, 200), priceIncludesTax: false, taxRateBps: rate }));
  const mapped = new Map(lines.map(l => [l.key, ids.get(l.key)!]));
  const stack = (extra: any): StackInput => ({ lines: json(lines), promotions: [], couponCodes: [], phase: 'PaymentSettled', currency: 'USD', pricesIncludeTax: false, shipping: 50, shippingTaxRateBps: 0, shippingIncludesTax: false, couponContext: { activeVerifications: [] }, ...extra });
  const saved = (s: any) => ({ totals: json(s.totals), lines: s.lines.map((l: any) => ({ id: l.orderLineId, quantity: l.quantity, lineTotal: l.lineGross })) });
  const checkout = (s: any) => chance(0.5) ? saved(s) : { totals: json(s.totals), lines: s.lines.map((l: any) => ({ id: l.orderLineId, quantity: l.quantity, lineTotal: l.lineNet })),
    financialLines: s.lines.map((l: any) => ({ id: l.orderLineId, quantity: l.quantity, unitPrice: l.unitListPrice, lineSubtotal: l.unitListPrice * l.quantity, lineDiscount: l.unitListPrice * l.quantity - l.lineNet, lineTax: 0, lineTotal: l.lineNet })) };
  let prior: any = imported ? null : snapshot(stack({}), mapped).saved; const sources: any[] = [], orderContext = { orderId, ...(chance(0.5) ? { shippingMethodCode: 'courier' } : {}) };
  let facts: any = imported ? { basis: imported.basis.basis, adjustments: imported.basis.adjustments } : { basis: [{ sourceId: 'current-shipping', amount: 50, includesTax: false, taxRateBps: 0 }], adjustments: { 'current-shipping': 0 } };
  let final: any[] = imported ? imported.basis.final : [{ sourceId: 'current-shipping', net: 50, gross: 50 }];
  for (let step = int(1, 4); step > 0; step--) { const mode = pick(['keep', 'revalidate-promotions', 'recalculate-keep-promotions']), waive = chance(0.3), sourceDigest = prior ? digest(prior) : imported!.basis.digest;
    const pairs = (basis: any[], adjustments: any = {}) => basis.map(b => { const a = b.amount + (adjustments[b.sourceId] ?? 0), f = 1 + b.taxRateBps / 10000; return { sourceId: b.sourceId, net: Math.round(b.includesTax ? a / f : a), gross: Math.round(b.includesTax ? a : a * f) }; });
    const removed = mode === 'recalculate-keep-promotions' && chance(0.15), repriced = removed ? [] : mode === 'recalculate-keep-promotions' || mode !== 'keep' && chance(0.3) ? facts.basis.map((b: any) => ({ ...b, amount: b.amount + int(0, 30) })) : undefined;
    const shippingLines = mode === 'keep' ? final : mode === 'revalidate-promotions' ? pairs(repriced ?? facts.basis) : pairs(repriced!, facts.adjustments);
    let next: any; try { next = snapshot(stack({ shipping: shippingLines.reduce((n, l) => n + l.net, 0), promotions: waive ? [{ id: uuid(), code: null, kind: 'free_shipping', scope: 'order', value: 0, priority: 0, sequence: 0, freeShipping: true, conditions: [] }] : [],
      retainedShipping: { sourceDigest, mode, lines: shippingLines, ...(repriced ? { repricedBasis: repriced } : {}), ...(chance(0.4) && facts.carriers ? { carriers: removed ? [] : facts.carriers } : {}) } }), mapped).saved; } catch { return; }
    sources.push({ id: uuid(), orderId, before: prior ? { ...checkout(prior), currentPricing: prior, ...(chance(0.5) ? { shipping: { methodCode: 'courier' } } : {}) } : imported!.before, after: { ...saved(next), currentPricing: next, currentPricingDigest: digest(next) }, settlement: { type: 'none' } });
    const view = readCurrentOrderPricingSnapshot(next, { currency: 'USD', orderLines: quantities(next), mode: 'settlement' })!;
    const got = call('shipping', { predecessor: view, sources, orderContext }); if (!got) return; facts = got; final = next.retainedShippingFinal; prior = next; }
}

function importedScenario() {
  const STORE = uuid(), SOURCE = 'vendure:' + pick(['a', 'b']), mapped = (entity: string, id: string) => migrationId(STORE, SOURCE, entity, id), orderId = mapped('order', '10'), includesTax = chance(0.3), taxRate = pick([0, 0, 20, 8.75]);
  const units = Array.from({ length: int(1, 3) }, () => int(0, 40)); if (!units.some(Boolean)) units[0] = 7; const credit = units.reduce((a, b) => a + b, 0), placed = units.length, quantity = chance(0.6) ? placed : int(0, placed);
  const allocation = JSON.stringify({ 40: units }), account = JSON.stringify({ id: 1, promotionId: 5, currencyCode: 'USD', balance: 0 }), actions = [{ code: 'account_credit_discount', args: [] }], conditions = [{ code: 'account_credit_eligible', args: [] }];
  const promotion = JSON.stringify({ id: 5, actions: chance(0.5) ? actions : JSON.stringify(actions), conditions: chance(0.5) ? conditions : JSON.stringify(conditions) });
  const transaction = JSON.stringify({ id: 2, accountCreditId: 1, orderId: 10, kind: 'REDEEM', status: 'POSTED', amount: chance(0.5) ? credit : String(credit), delta: -credit, allocation: chance(0.5) ? allocation : JSON.parse(allocation) });
  const hasShipping = chance(0.6), hasSurcharge = chance(0.3), second = chance(0.5), taxLines = taxRate ? [{ taxRate: chance(0.5) ? taxRate : String(taxRate) }] : [];
  const source = [{ id: 40, orderId: 10, quantity, orderPlacedQuantity: placed, listPrice: int(60, 300), listPriceIncludesTax: includesTax, adjustments: [...(chance(0.3) ? [{ amount: -int(1, 20), type: 'PROMOTION', adjustmentSource: 'PROMOTION:9' }] : []), { amount: -credit, type: 'PROMOTION', adjustmentSource: 'PROMOTION:5', data: { itemDistribution: units.map(n => -n) } }], taxLines, ...(hasShipping ? { shippingLineId: 60 } : {}) },
    ...(second ? [{ id: 41, orderId: 10, quantity: int(0, 2), orderPlacedQuantity: 2, listPrice: int(1, 90), listPriceIncludesTax: includesTax, adjustments: [], taxLines, ...(hasShipping && chance(0.5) ? { shippingLineId: 60 } : {}) }] : [])] as any[];
  const shipList = int(0, 200), shipAdjustment = chance(0.4) ? -int(0, shipList) : 0, shipRate = pick([0, 20]), shipNet = hasShipping ? Math.round(includesTax ? (shipList + shipAdjustment) / (1 + shipRate / 100) : shipList + shipAdjustment) : 0, shipGross = hasShipping ? Math.round(includesTax ? shipList + shipAdjustment : (shipList + shipAdjustment) * (1 + shipRate / 100)) : 0;
  const fee = pick([-300, 25, 40]), feeGross = Math.round(fee * 1.2), feeLine = { id: 70, orderId: 10, description: 'Fee', listPrice: fee, listPriceIncludesTax: false, taxLines: [{ taxRate: 20 }] };
  const sub = pick(['999', '12345678901234567890', '-4']);
  const payload: any = { version: 1, format: 'retained-pg-jsonb-text-v1', sourceKey: SOURCE, sourceOrderId: '10', sourceOrderRecord: `{"id": 10, "currencyCode": "USD", "couponCodes": ["CREDIT"], "note": "a \\"{,}\\" b", "nested": {"subTotal": [1, "}"]}, "subTotal": ${sub}, "subTotalWithTax": 999, "shipping": null, "shippingWithTax": 0}`,
    channel: { sourceId: '1', projection: 'pricing-v1', sourceRecord: JSON.stringify({ id: 1, defaultCurrencyCode: 'USD', pricesIncludeTax: includesTax, defaultTaxZoneId: null }), orderChannelRecord: JSON.stringify({ orderId: 10, channelId: 1 }) },
    shippingMethods: hasShipping ? [{ sourceId: '3', sourceRecord: JSON.stringify({ id: 3, code: 'ups' }) }] : [], header: { subTotal: sub, subTotalWithTax: '999', shipping: null, shippingWithTax: '0' },
    shippingLines: hasShipping ? [{ sourceId: '60', sourceRecord: JSON.stringify({ id: 60, orderId: 10, shippingMethodId: 3, listPrice: shipList, listPriceIncludesTax: includesTax, adjustments: shipAdjustment ? [{ amount: shipAdjustment }] : [], taxLines: shipRate ? [{ taxRate: shipRate }] : [] }) }] : [],
    surcharges: hasSurcharge ? [{ sourceId: '70', sourceRecord: JSON.stringify(feeLine) }] : [], lines: source.map(l => ({ sourceId: String(l.id), orderLineId: mapped('order-line', String(l.id)), sourceRecord: JSON.stringify(l) })) };
  const editBasisV1 = { ...payload, sourceDigest: orderEditStoredFingerprint(payload) }, native = source.map(l => ({ id: mapped('order-line', String(l.id)), storeId: STORE, orderId, quantity: l.quantity, ...vendureLineMoney(l), metadata: { vendure: { id: String(l.id) } } }));
  const net = native.reduce((n, l) => n + l.lineSubtotal - l.lineDiscount, 0), gross = native.reduce((n, l) => n + l.lineTotal, 0);
  const totals = { subtotal: native.reduce((n, l) => n + l.lineSubtotal, 0), discountTotal: native.reduce((n, l) => n + l.lineDiscount, 0), shippingTotal: shipNet, taxTotal: gross - net + shipGross - shipNet + (hasSurcharge ? feeGross - fee : 0), grandTotal: gross + shipGross + (hasSurcharge ? feeGross : 0), pointsDiscount: 0 };
  const line40 = native[0]!.id, accountSource = { id: mapped('account-credit', '1'), storeId: STORE, promotionId: mapped('promotion', '5'), currency: 'USD', sourceKey: SOURCE, sourceId: '1', sourceRecord: account, sourcePromotionRecord: promotion, sourceDigest: orderEditStoredFingerprint({ format: 'retained-pg-jsonb-text-v1', account, promotion }), promotion: { id: mapped('promotion', '5'), storeId: STORE, type: 'account_credit' } };
  const redemptionSource = { id: mapped('account-credit-transaction', '2'), storeId: STORE, sourceKey: SOURCE, sourceId: '2', sourceRecord: transaction, sourceDigest: orderEditStoredFingerprint({ format: 'retained-pg-jsonb-text-v1', transaction }), allocation, sourceOrderId: '10', orderId, accountCreditId: accountSource.id, kind: 'REDEEM', status: 'POSTED', amount: credit, delta: -credit, operationalAllocation: { [line40]: units } };
  const storedOrder = { id: orderId, storeId: STORE, currency: 'USD', ...totals, metadata: chance(0.5) ? {} : { loyalty: { pointsDiscount: 0 } } }; delete (storedOrder as any).pointsDiscount;
  const financial = { totals: json(totals), storedOrder, financialLines: native, lines: native.map(l => ({ id: l.id, quantity: l.quantity, lineTotal: l.lineTotal })), importedPricingBasis: importedPricingBasis({ storeId: STORE, orderId, currency: 'USD', sourceKey: SOURCE, sourceOrderId: '10', editBasisV1 }) };
  const ids = new Map(native.map(l => [l.id, l.id])), lines = source.map((l, i) => ({ key: native[i]!.id, quantity: l.quantity, placedQuantity: Math.max(l.quantity, l.orderPlacedQuantity), unitListPrice: l.listPrice, priceIncludesTax: includesTax, taxRateBps: taxRate * 100 }));
  const order: Order = { orderId, inclusive: includesTax, tax: taxRate * 100, lines, ids, shipping: shipNet, shipTax: 0, raw: { digest: editBasisV1.sourceDigest, final: hasShipping ? [{ sourceId: '60', net: shipNet, gross: shipGross }] : [],
    lines: hasShipping ? [{ sourceId: '60', net: Math.round(includesTax ? shipList / (1 + shipRate / 100) : shipList), gross: Math.round(includesTax ? shipList : shipList * (1 + shipRate / 100)) }] : [], charges: hasSurcharge ? [{ sourceId: '70', net: fee, gross: feeGross }] : [] } };
  if (hasShipping && !includesTax && chance(0.3)) { directShipping({ before: financial, order: { ...order, lines: json(lines) }, basis: { digest: editBasisV1.sourceDigest, basis: [{ sourceId: '60', amount: shipList, includesTax, taxRateBps: shipRate * 100 }], adjustments: { 60: shipAdjustment }, final: [{ sourceId: '60', net: shipNet, gross: shipGross }] } }); return; }
  const evidence: any = { redemption: redemptionSource, history: [], historyComplete: true, refunds: [], refundsComplete: true, importedSource: { accountSource, redemptionSource } };
  if (chance(0.25)) { const r: any = planCreditUnitReturn({ ...evidence, orderLineId: line40, originalIndexes: [int(0, placed - 1)], operation: { kind: 'manual_return', id: 'captured' } }); if (r.ok && r.posting) evidence.history.push({ ...r.posting, id: 'source-return' }); }
  if (second && chance(0.5)) evidence.refunds.push({ id: 'historical', state: pick(['Settled', 'Pending', 'Failed']), amount: 17, metadata: { vendureId: '77', creditRestoration: 1 }, lines: [{ id: 'h1', orderLineId: native[1]!.id, quantity: 1, amount: 17 }] });
  let origin: any; try { origin = buildImportedCreditOrigin({ storeId: STORE, orderId, currency: 'USD', metadata: { vendure: { id: '10', sourceKey: SOURCE, editBasisV1 } }, couponCodes: ['CREDIT'], totals, lines: native, accountSource, redemptionSource, evidence }); } catch { return; }
  const adopting = { ...evidence, importedOrigin: origin }, row = { id: uuid(), orderId, before: { ...financial, currentPricing: origin }, after: {} };
  if (evidence.refunds[0]?.state === 'Pending' && chance(0.6)) adopting.refunds = [{ ...evidence.refunds[0], state: pick(['Settled', 'Failed', 'Created']) }];
  if (chance(0.3)) call('read', { raw: origin, context: { currency: 'USD', orderLines: native, mode: 'refund', totals, creditEvidence: evidence, pricingSources: [row] } });
  const view = call('read', { raw: origin, context: { currency: 'USD', orderLines: native, mode: 'settlement', totals, creditEvidence: adopting } });
  if (view && chance(0.3)) call('shipping', { predecessor: view, evidence: adopting, sources: [] });
  if (view) editChain(order, origin, adopting, view, r => ({ ...r, before: { ...financial, ...r.before } }));
}
it('writes the corpus', () => {
  const want = N(30000);
  while (rows < want) { const kind = int(0, 9); if (kind < 4) nativeScenario(); else if (kind < 6) directShipping(); else importedScenario(); }
  w.end();
}, 1200000);
