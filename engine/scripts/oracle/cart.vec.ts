/** Differential scenarios for internal/cart: random shops and shoppers against the real HTTP app. Go must answer with the
 *  same status and the same bytes, and leave the same rows. Stripe and the availability publisher are replaced by stubs
 *  that both sides implement alike, because they are other packages. */
import { it, vi } from 'vitest';
import { sql } from 'drizzle-orm';
const published: string[] = [];
vi.mock('../src/manifest/stock-hook.js', async (real) => ({ ...(await real() as object), onStockChanged: (slug: string) => { published.push(slug); } }));
vi.mock('../src/payments/stripe-reconcile.js', async (real) => ({ ...(await real() as object),
  stripeDiscoverable: async (_: string, config: any) => !!config?.stubStripe,
  discoverUntrackedForOrder: async (storeId: string, o: any) => { const { withStore } = await import('../src/db/client.js'); if (o.metadata?.stubHeld) return { held: true };
    await withStore(storeId, (tx) => tx.execute(sql`UPDATE "order" SET metadata = coalesce(metadata, '{}'::jsonb) || '{"stripeDiscovery":{"checkedAt":"x"}}'::jsonb WHERE id = ${o.id}`)); return { held: false }; },
  cancelOrderStripeIntents: async (storeId: string, orderId: string) => { const { withStore } = await import('../src/db/client.js'); await withStore(storeId, async (tx) => {
    await tx.execute(sql`UPDATE payment_attempt SET status = 'cancelled' WHERE order_id = ${orderId} AND operation = 'intent' AND status = 'open'`);
    await tx.execute(sql`UPDATE "order" SET state = 'Paid' WHERE id = ${orderId} AND metadata ? 'stubPaid'`); }); } }));
import { createHash } from 'node:crypto';
import { createApp } from '../src/app.js';
import { closePools, withStore } from '../src/db/client.js';
import { chance, creditRows, generate, insert, int, pick, q, spelled, when } from './cart-lib.js';
import { price, RATES } from './fuzz-lib.js';

const sha = (s: string) => createHash('sha256').update(s).digest('hex');
const life = (a: string, b: string) => `CASE WHEN ${a} < now() + interval '9 days' THEN round(extract(epoch FROM ${a} - ${b}) / 10) * 10 END`;
const dump = (s: string) => `SELECT jsonb_build_object(
  'carts', (SELECT jsonb_agg(jsonb_build_object('id', id, 'token', CASE WHEN token LIKE 'tok-%' THEN token ELSE '*' END, 'customer', customer_id, 'status', status, 'order', converted_order_id, 'email', email, 'revision', revision, 'codes', coupon_codes,
     'updated', ${when('updated_at')}, 'life', CASE WHEN ${when('updated_at')} = 'now' THEN ${life('expires_at', 'updated_at')} END) ORDER BY id) FROM cart WHERE store_id = '${s}'),
  'lines', (SELECT jsonb_agg(jsonb_build_object('cart', cart_id, 'sku', sku, 'quantity', quantity, 'variant', variant_id) ORDER BY cart_id, created_at, id) FROM cart_line WHERE store_id = '${s}'),
  'claims', (SELECT jsonb_agg(to_jsonb(p) - 'id' - 'created_at' || jsonb_build_object('retired_at', retired_at IS NOT NULL) ORDER BY claim_hash) FROM legacy_cart_claim p WHERE store_id = '${s}'),
  'orders', (SELECT jsonb_agg(jsonb_build_object('id', id, 'state', state, 'metadata', metadata) ORDER BY id) FROM "order" WHERE store_id = '${s}'),
  'orderLines', (SELECT jsonb_agg(jsonb_build_object('id', id, 'cancelled', cancelled_qty) ORDER BY id) FROM order_line WHERE store_id = '${s}'),
  'stock', (SELECT jsonb_agg(jsonb_build_object('id', variant_id, 'allocated', allocated, 'on_hand', on_hand) ORDER BY variant_id) FROM stock WHERE store_id = '${s}'),
  'reservations', (SELECT jsonb_agg(jsonb_build_object('id', id, 'state', state, 'reason', release_reason) ORDER BY id) FROM order_reservation WHERE store_id = '${s}'),
  'ledger', (SELECT jsonb_agg(jsonb_build_object('id', id, 'kind', kind, 'points', points, 'ref', source_ref, 'actor', actor) ORDER BY id) FROM loyalty_ledger WHERE store_id = '${s}'),
  'credit', (SELECT jsonb_agg(jsonb_build_object('id', id, 'kind', kind, 'status', status, 'amount', amount) ORDER BY id) FROM account_credit_transaction WHERE store_id = '${s}'),
  'audit', (SELECT jsonb_agg(to_jsonb(p) - 'at' - 'created_at' ORDER BY id) FROM audit_log p WHERE store_id = '${s}'))::text AS dump`;

const COUNTRIES = ['US', 'us', ' de ', 'DE', 'FR', 'XX', ''], METHODS = ['std', 'Express', 'free', 'std-2', 'std_3', 'zz'];
it('writes the scenarios', async () => {
  const app = createApp();
  await generate('cart', 120, dump, async (sc, _call, start) => {
    const S = sc.store, inclusive = chance(0.35), customers = [0, 1].map((i) => sc.id('1', i)), emails = ['ann@example.com', 'bob@example.com'], T = { created_at: '2026-01-01', updated_at: '2026-01-01' };
    const loyal = chance(0.5), config: any = { ...(chance(0.3) ? { pricing: { variantRule: pick(['sale', 'preorder', 'x']) } } : {}), ...(chance(0.25) ? { cart: { ttlDays: pick([2, 0.5, 0, '3']) } } : {}), ...(chance(0.5) ? { stubStripe: true } : {}),
      ...(loyal ? { loyalty: { enabled: chance(0.9), earnRatePerDollar: pick([1, 10]), pointsPerDollarOff: pick([10, 100]), minRedeemPoints: pick([0, 50]), ...(chance(0.3) ? { maxRedeemPercentOfSubtotal: 50 } : {}), productMultipliers: chance(0.4) ? [{ productId: sc.id('6', 0), multiplier: 2.5 }] : [] } } : {}) };
    // ── catalogue
    for (const i of [0, 1]) {
      const image = chance(0.5) ? sc.id('0', i) : null;
      if (image) sc.seed.push(insert('asset', { id: image, store_id: S, path: `img/p${i}.webp` }));
      sc.seed.push(insert('product', { id: sc.id('6', i), store_id: S, slug: 'prod-' + i, name: pick(['Tee', 'Tee <b>&"', 'Čepice x']), status: 'active', featured_asset_id: image, ...(i ? {} : { tags: ['blue'] }) }));
    }
    const skus: string[] = [], bare = chance(0.25); // bare: goods that are free or sold out, so that a credit has nothing to pay for
    for (let i = 0; i < 7; i++) {
      const sku = pick(['SKU-', 'sku/', 'é ']) + i, preorder = chance(0.2), kind = pick(['physical', 'physical', 'physical', 'physical', 'physical', 'digital_download', 'license']); skus.push(sku);
      sc.seed.push(insert('product_variant', { id: sc.id('7', i), store_id: S, product_id: sc.id('6', i % 2), sku, name: 'V' + i, price: bare && chance(0.6) ? 0 : price(), sale_price: pick([null, null, 0, int(1, 900)]), is_pre_order: preorder, pre_order_price: pick([null, 0, int(1, 900)]), ship_date: chance(0.3) ? '2027-03-04T05:06:07.123456Z' : null,
        enabled: chance(0.93), deleted_at: chance(0.05) ? '2026-01-01' : null, fulfillment_type: kind, backorder_label: pick([null, ' Ships in 3 weeks ', '  ']), metafields: pick([null, { shipDateLabel: 'Spring' }, { shipDateLabel: '' }, { shipDateLabel: 5 }, { vendureId: String(100 + i) }, { vendureId: '777' }]) }));
      if (chance(0.88)) sc.seed.push(insert('stock', { variant_id: sc.id('7', i), store_id: S, on_hand: bare && chance(0.5) ? 0 : pick([0, 2, 5, 50, 50, 50, 2000000000]), incoming: pick([0, 0, 3, 20]), allocated: pick([0, 0, 1, 4]) }));
      if (chance(0.25)) for (const k of [0, 1]) { sc.seed.push(insert('asset', { id: sc.id('8', i * 2 + k), store_id: S, path: `img/v${i}-${k}.webp` }), insert('variant_asset', { store_id: S, variant_id: sc.id('7', i), asset_id: sc.id('8', i * 2 + k), position: pick([1, 1, 0]) })); }
    }
    for (const i of [0, 1, 2]) if (chance(0.6)) sc.seed.push(insert('tax_zone', { store_id: S, name: 'z' + i, countries: pick([['DE', 'fr'], ['US'], ['de '], ['FR', 'US']]), rate: pick(RATES), priority: pick([i, 1]), enabled: chance(0.85) }));
    const codes: string[] = [];
    METHODS.slice(0, chance(0.12) ? 0 : int(1, 5)).forEach((code) => sc.seed.push(insert('shipping_method', { store_id: S, code, name: code.toUpperCase(), enabled: chance(0.9), calculator: { flat: code === 'free' ? 0 : pick([500, 500, 999]), ...(code === 'free' ? { min: pick([2000, 100000]) } : {}), ...(chance(0.2) ? { countries: ['US', 'DE'], exclude: chance(0.3) } : {}), ...(chance(0.2) ? { subtotalBasis: 'discounted_with_tax' } : {}), ...(chance(0.15) ? { taxRate: 1900 } : {}), ...(chance(0.15) ? { taxInclusive: chance(0.5) } : {}), ...(chance(0.1) ? { requireCountry: true } : {}) } })));
    for (let i = 0, n = int(0, 4); i < n; i++) {
      const code = i ? pick(['SAVE', 'Ship', 'été', 'BIG']) + i : null, type = pick(['percentage', 'fixed', 'free_shipping', 'percentage']); if (code) codes.push(code);
      sc.seed.push(insert('promotion', { id: sc.id('c', i), store_id: S, code, type, value: type === 'percentage' ? int(1, 50) : int(1, 3000), priority: i, stack_order: i, free_shipping: chance(0.15), discount_scope: pick(['line', 'order']), usage_limit: pick([null, null, null, 1]), used_count: pick([0, 0, 1]), per_customer_usage_limit: pick([null, null, 1]), enabled: chance(0.93),
        conditions: pick([null, null, [{ code: 'minimum_order_amount', args: [{ name: 'amount', value: '1500' }, { name: 'taxInclusive', value: 'false' }] }], [{ code: 'at_least_n_with_tags', args: [{ name: 'tags', value: '["blue"]' }] }], [{ code: 'verified_customer', args: [{ name: 'categories', value: '["military"]' }] }]]) }));
    }
    if (chance(0.5)) { sc.seed.push(...creditRows(sc, 0, 'CREDIT', { priority: 90, stack_order: 90 }, { balance: pick([0, 700, 5000]), currency: 'USD', source_promotion_record: null, disabled: false, ...T }).rows); codes.push('CREDIT', 'CREDIT'); }
    // ── shoppers
    customers.forEach((id, i) => { sc.seed.push(insert('customer', { id, store_id: S, email: emails[i], email_verified: chance(0.8), ...(chance(0.3) ? { active_verifications: ['military'] } : {}) }));
      sc.seed.push(insert('session', { id: sc.id('9', i), store_id: S, customer_id: id, token_hash: sha(`sess-${sc.hex}-${i}`), expires_at: i === 1 && chance(0.1) ? '2026-01-01' : '2090-01-01' }));
      if (loyal) for (let k = 0, n = int(0, 3); k < n; k++) sc.seed.push(insert('loyalty_ledger', { store_id: S, customer_id: id, kind: 'import', points: int(20, 900), created_at: '2026-01-01', expires_at: pick([null, null, '2026-02-01', '2090-01-01']) })); });
    const cartIds: string[] = [], tokens: string[] = [], orders: string[] = [];
    for (let i = 0, n = int(2, 5); i < n; i++) {
      const id = sc.id('b', i), status = pick(['active', 'active', 'active', 'abandoned', 'converted', 'converted', 'merged']), order = status === 'converted' && chance(0.92) ? sc.id('2', i) : null; cartIds.push(id); tokens.push(`tok-${sc.hex}-${i}`);
      const lines: string[] = [], count = chance(0.05) ? pick([199, 200, 201, 230]) : int(0, 4);
      if (order) { orders.push(order);
        sc.seed.push(insert('order', { id: order, store_id: S, code: 'O' + i, customer_id: pick([null, customers[0]]), state: pick(['PendingPayment', 'PendingPayment', 'PendingPayment', 'PendingPayment', 'Cancelled', 'Paid']), created_at: '2026-01-01', updated_at: '2026-01-01', grand_total: 1000,
          metadata: pick([null, null, { loyalty: { redeemPoints: 20 } }, { stubHeld: 1 }, { stubPaid: 1 }, { stripeDiscovery: { checkedAt: 'x' } }, { stripeDiscovery: { hold: true } }, { vendure: { financialReconciliationV1: null } }]) }));
        for (let k = 0, m = int(1, 3); k < m; k++) sc.seed.push(insert('order_line', { id: sc.id('f', i * 10 + k), store_id: S, order_id: order, variant_id: pick([null, sc.id('7', 0), sc.id('7', 1), sc.id('7', 2)]), variant_sku: 'x', variant_name: 'x', quantity: int(1, 3), fulfilled_qty: pick([0, 0, 1]), unit_price: 1, line_subtotal: 1, line_total: 1 }));
        if (chance(0.35)) sc.seed.push(insert('payment_attempt', { store_id: S, order_id: order, operation: pick(['intent', 'intent', 'charge']), method: 'stripe', account_id: 'a', mode: 'test', amount: 1000, currency: 'USD', idempotency_key: 'k' + i, fingerprint: 'f', status: pick(['open', 'open', 'failed', 'cancelled', 'processing', 'unknown']) }));
        if (chance(0.1)) sc.seed.push(insert('payment', { store_id: S, order_id: order, amount: 1000, method: 'stripe', state: pick(['Pending', 'Failed']) }));
        if (chance(0.3)) sc.seed.push(insert('order_reservation', { id: sc.id('3', i), store_id: S, order_id: order, kind: 'k', owner_key: 'o' + i }));
        if (chance(0.3)) sc.seed.push(insert('loyalty_ledger', { store_id: S, customer_id: customers[0], order_id: order, kind: 'redeem', points: -20, source_ref: 'redeem:' + order, reason: 'checkout_redemption', created_at: '2026-01-02' }));
        if (codes.includes('CREDIT') && chance(0.3)) sc.seed.push(insert('account_credit_transaction', { store_id: S, account_credit_id: sc.id('e', 0), kind: 'RESERVE', status: 'PENDING', amount: 1, delta: 0, idempotency_key: 'hold:' + i, order_id: order, order_code: 'O' + i, ...T })); }
      sc.seed.push(insert('cart', { id, store_id: S, token: tokens[i], status, converted_order_id: order, customer_id: pick([null, null, customers[0], customers[0], customers[1]]), email: pick([null, 'guest@example.com', emails[0]]), revision: pick([0, 0, 3]), expires_at: '2090-01-01', ...T, coupon_codes: pick([['zz'], ...Array(3).fill(codes.length ? [spelled(pick(codes)).trim()] : ['zz'])]) }).replace("ARRAY['zz']::text[]", "'{}'"));
      for (let k = 0; k < count; k++) lines.push(insert('cart_line', { id: sc.id('d', 1000 + i * 300 + k), store_id: S, cart_id: id, sku: count > 100 ? 'bulk-' + k : skus[(k * 2 + i) % 7], variant_id: null, quantity: pick([1, 1, 2, 3, 60, ...(chance(0.1) ? (bare ? [9990] : [9990, 2147483600]) : [])]), created_at: pick(['2026-01-01', '2026-01-02']) }));
      sc.seed.push(...lines.map((l) => l + ' ON CONFLICT DO NOTHING'));
    }
    for (const [i, id] of [sc.id('4', 0), sc.id('4', 1)].entries()) sc.seed.push(insert('legacy_session_grant', { id, store_id: S, source_key: 'v', source_session_id: 's' + i, token_hash: sha(i ? `legacy-${sc.hex}` : `sess-${sc.hex}-0`), authenticated: !i, ...(i ? {} : { source_user_id: 'u', source_customer_id: 'c', customer_id: customers[0], session_id: sc.id('9', 0) }),
      cart_id: chance(0.7) ? pick(cartIds) : null, coupon_code: pick([null, 'SAVE1']), country_code: pick([null, 'DE']), expires_at: chance(0.9) ? '2090-01-01' : '2026-01-01' }));
    await start(config, { tax_rate: pick(RATES), tax_inclusive: inclusive, shipping_taxable: chance(0.5) });

    // ── requests
    const created: string[] = [], claims = [0, 1].map((i) => sc.id('5', i));
    const request = async (method: string, path: string, body: unknown, headers: Record<string, string> = {}) => {
      const raw = body === undefined ? undefined : typeof body === 'string' ? body : JSON.stringify(body), h: Record<string, string> = { 'x-store-slug': `port-${sc.hex}`, 'x-request-id': `r-${sc.ops.length}`, ...(raw === undefined ? {} : { 'content-type': 'application/json' }), ...headers };
      if (h['content-type'] === '') delete h['content-type'];
      published.length = 0;
      // bytes: fetch gives a string body a content type of its own
      const r = await app.request(path.replace(/\{new:(\d+)\}/, (_, i) => created[Number(i)]!), { method, headers: h, ...(raw === undefined ? {} : { body: new TextEncoder().encode(raw) }) }), text = await r.text();
      const made = r.status === 200 && /"token":"([0-9a-f]{8}-[0-9a-f-]{27})"/.exec(text); if (made && !created.includes(made[1]!)) created.push(made[1]!);
      sc.ops.push({ op: method + ' ' + path.replace(/\?.*/, '').replace(/^\/v1\/shop\/cart/, '').replace(/^\/(tok-|\{|none)[^/]*/, '/:token'), method, path, body: raw ?? null, headers: h, status: r.status, cache: r.headers.get('cache-control'), text: text.replace(/"token":"[0-9a-f]{8}-[0-9a-f-]{27}"/g, '"token":"*"').replace(/in \d+s"/, 'in Ns"'), published: [...published],
        ...(r.status >= 400 ? { error: String(r.status) } : {}) });
      return r;
    };
    if (sc.n % 40 === 7) { for (let i = 0; i < 62; i++) await request('GET', '/v1/shop/cart/none', undefined); return; }
    const token = () => pick([...tokens, ...tokens, ...created.map((_, i) => `{new:${i}}`), 'none']);
    const auth = (): Record<string, string> => pick([{}, { authorization: `Bearer sess-${sc.hex}-0` }, { authorization: `Bearer sess-${sc.hex}-1` }, { authorization: 'Bearer nope' }]);
    const names = () => Array.from({ length: int(0, 3) }, () => codes.length && chance(0.9) ? spelled(pick(codes)) : 'nope');
    const quote = () => ({ ...(chance(0.2) ? { couponCode: chance(0.2) ? '' : chance(0.05) ? 'x'.repeat(256) : codes.length ? spelled(pick(codes)) : 'nope' } : {}), ...(chance(0.3) ? { couponCodes: names() } : {}), ...(chance(0.4) ? { pricingIntent: pick(['preview', 'checkout']) } : {}), ...(chance(0.4) ? { shippingMethodCode: pick(METHODS) } : {}), ...(chance(0.3) ? { redeemPoints: pick([1, 60, 100, 5000]) } : {}), ...(chance(0.5) ? { shipCountry: pick(COUNTRIES) } : {}) });
    const items = (zero = true, max = 4) => Array.from({ length: int(0, max) }, () => ({ sku: chance(0.06) ? 'missing' : pick(skus), quantity: zero && chance(0.2) ? 0 : pick([1, 1, 1, 2, 3, 7, 60, ...(chance(0.15) ? [9999, 5000] : [])]) }));
    const revision = async (t: string) => { const rows = await withStore(S, (tx) => tx.execute(sql.raw(`SELECT revision FROM cart WHERE token = ${q(t.replace(/\{new:(\d+)\}/, (_, i) => created[Number(i)]!))}`))); return chance(0.12) ? 99 : (rows.rows[0] as any)?.revision ?? 0; };
    for (let k = 0, n = int(8, 18); k < n; k++) {
      const t = token(), base = `/v1/shop/cart/${t}`;
      switch (pick(['estimate', 'estimate', 'create', 'create', 'get', 'get', 'get', 'ship', 'ship', 'express', 'express', 'lines', 'lines', 'lines', 'lines', 'reopen', 'reopen', 'identify', 'identify', 'merge', 'merge', 'legacy', 'legacy', 'bad'])) {
        case 'estimate': await request('POST', '/v1/shop/cart/estimate', { items: [...items(false, 3), { sku: pick(skus), quantity: 1 }], ...(chance(0.3) ? { shipping: int(0, 2000) } : {}), ...quote() }, auth()); break;
        case 'create': await request('POST', '/v1/shop/cart', { ...(chance(0.8) ? { items: items() } : {}), ...(chance(0.3) ? { email: pick(['New.Guest@Example.com', emails[0]]) } : {}), ...quote() }, auth()); break;
        case 'get': case 'ship': { const p = new URLSearchParams(); const f: any = quote(); for (const [key, v] of Object.entries(f)) p.set(key, key === 'couponCodes' ? JSON.stringify(v) : String(v)); if (Math.abs(int(0, 1)) || k % 2) p.set('includeShippingMethods', pick(['1', '1', '1', '0'])); if (p.get('includeShippingMethods') === '1' && chance(0.8)) p.set('shipCountry', pick(['US', 'de', 'FR', 'usa'])); await request('GET', `${base}?${p}`, undefined, auth()); break; }
        case 'express': await request('POST', `${base}/express-quote`, { country: pick(['US', 'de', 'FR']), ...(chance(0.4) ? { shippingMethodCode: pick(METHODS) } : {}), ...(chance(0.3) ? { couponCodes: names() } : {}), ...(chance(0.3) ? { redeemPoints: 60 } : {}) }, auth()); break;
        case 'lines': { const append = chance(0.45), r = await revision(t); await request('PATCH', `${base}/lines`, { lines: items(!append || chance(0.1)), ...(append ? (chance(0.7) ? {} : quote()) : { ...quote(), expectedRevision: r }) }, auth()); break; }
        case 'reopen': await request('POST', `${pick([base, ...tokens.map((x) => `/v1/shop/cart/${x}`)])}/reopen`, undefined, auth()); break;
        case 'identify': { const r = await revision(t); await request('PATCH', base, { email: pick(['Guest@Example.com', 'BOB@example.com', emails[0]]), ...(chance(0.9) ? { expectedRevision: r } : {}) }, auth()); break; }
        case 'merge': { const r = await revision(t); await request('POST', `${base}/merge${chance(0.9) ? `?expectedRevision=${r}` : ''}`, undefined, chance(0.85) ? { authorization: `Bearer sess-${sc.hex}-${int(0, 1)}` } : {}); break; }
        case 'legacy': await request('POST', '/v1/shop/cart/legacy-migration', { claimId: pick(claims), items: pick([null, null, [], [{ variantId: '101', quantity: 2 }, { variantId: '777', quantity: 1 }, { variantId: '101', quantity: 1 }], [{ variantId: '103', quantity: 5000 }, { variantId: '103', quantity: 5000 }]]), ...(chance(0.3) ? { couponCode: pick([null, 'SAVE1', '']) } : {}), ...(chance(0.3) ? { couponCodes: names() } : {}), ...(chance(0.4) ? { countryCode: pick([null, 'FR']) } : {}) },
          pick([{ authorization: `Bearer sess-${sc.hex}-0` }, { 'x-vendure-session-token': `legacy-${sc.hex}` }, { 'x-vendure-session-token': `legacy-${sc.hex}` }, {}])); break;
        default: {
          const route = pick([['POST', '/v1/shop/cart/estimate'], ['POST', '/v1/shop/cart'], ['PATCH', `${base}/lines`], ['PATCH', base], ['POST', `${base}/express-quote`], ['POST', '/v1/shop/cart/legacy-migration'], ['GET', base], ['POST', `${base}/merge`]] as const);
          if (route[0] === 'GET' || route[1].endsWith('/merge')) { await request(route[0], route[1] + '?' + pick(['couponCodes=x', 'couponCodes=["a"]&couponCodes=["b"]', 'couponCodes=[1]', 'couponCodes=%5B%22a%22%5D', 'redeemPoints=1e400', 'redeemPoints=0x10', 'redeemPoints=-0.5', 'redeemPoints=1&redeemPoints=2', 'includeShippingMethods=2&pricingIntent=x', 'couponCode=a&couponCode=b&shipCountry=a&shipCountry=b', 'expectedRevision=x', 'expectedRevision=', 'expectedRevision=1.5&expectedRevision=2', 'expectedRevision=+1', 'couponCode=', 'shipCountry=%E9&couponCode=a+b%2Bc', '%63ouponCode=q']), undefined, auth()); break; }
          const wrong = pick<any>([null, [], 5, '{', '', '{"items":[{"sku":"a","quantity":1e400}],"lines":[{"sku":"a","quantity":1e17}],"expectedRevision":-1e17,"email":5}', '{"a":1}x', {}, { items: null, lines: null, email: null, country: null, claimId: null }, { items: [], lines: [], email: 'x', country: 'USA', claimId: 'x', extra: 1, 2: 1, 1: 1 }, { items: 'a', lines: {}, email: 'a..b@c.co', country: 'é!', claimId: claims[0], couponCode: 5, countryCode: 'us' },
            { items: [1, {}, { sku: 1, quantity: '1' }, { sku: 'a', quantity: 1.5 }, { sku: 'a', quantity: -1 }], lines: [null, { sku: 'a' }, { quantity: -2 }], claimId: claims[0], email: 'a@b.co' }, { items: Array(201).fill({ sku: 'a', quantity: 1, variantId: '1' }), lines: Array(201).fill(0), country: 'US', claimId: claims[1], email: 'a@b.co' },
            { items: [{ sku: 'a', quantity: 1, variantId: 'x' }], lines: [{ sku: 'a', quantity: 1 }], country: 'us', email: 'a@b.co', claimId: claims[0], couponCodes: pick([Array(21).fill('a'), Array(101).fill('a'), ['', 'x'.repeat(256), 4], {}, [null]]), pricingIntent: pick(['z', 4, null]), shippingMethodCode: pick([null, 5, '', 'x'.repeat(256)]), redeemPoints: pick([0, 1.5, 1e10, '5']), shipCountry: [], shipping: -1, expectedRevision: pick(['1', 1.5, null]) }]);
          await request(route[0], route[1], wrong, pick([{}, {}, {}, {}, { 'content-type': 'text/plain' }, { 'content-type': 'application/json; charset=utf-8' }, { 'content-type': 'application/vnd.api+json' }, { 'content-type': 'application/jsonx' }, { 'content-type': '' }]));
          if (chance(0.3)) await request(route[0], route[1], undefined);
        }
      }
    }
  });
  await closePools();
});
