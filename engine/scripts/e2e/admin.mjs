/** A working day of a shop's staff, through both engines over real sockets, in lockstep (lockstep.mjs): products and stock whose
 *  changes the shop shows with the next request, orders that are paid, shipped, cancelled and refunded, settings, discounts,
 *  gift cards, credit, reviews, images and reports; then what the audit log says about all of it.
 *  Usage: STORE_ID=… admin.mjs <baseTS> <baseGo>. The databases are identical clones seeded with journey.sql and admin.sql, and
 *  each engine has its own ASSET_DIR.
 *  Nothing is signed in beforehand: the staff sign in with the password that admin.sql sets. */
import { finish, get, post, step, want } from './lockstep.mjs';

const as = (who) => ({ authorization: (s) => `Bearer ${s[who]}`, 'x-store-id': process.env.STORE_ID, 'x-store-slug': null });
const owner = as('admin'), clerk = as('clerk'), reader = as('reader'), text = (v, s) => (typeof v === 'function' ? v(s) : v);
/** One staff request that must be answered with `status`. The path and the body may use what earlier answers saved. */
async function staff(status, name, method, path, body, after, headers = owner) {
  want(await step(name, (s) => ({ method, path: '/v1/admin/' + text(path, s), body: text(body, s), headers }), after), status, name);
}
const shop = async (status, name, path) => want(await step(`shop: ${name}`, (s) => ({ method: 'GET', path: '/v1/shop/' + text(path, s) })), status, name);
const id = (key) => (s, j) => { s[key] = j.id; };

// ── sign in: every token below is one this engine issued in answer to the password
const password = 'journey password 1', signIn = (who, secret) => post('/v1/admin/login', { email: `journey-${who}@example.com`, password: secret, returnToken: true });
want(await step('a wrong password', signIn('admin', 'not the password')), 401, 'wrong password');
for (const who of ['admin', 'clerk', 'reader']) want(await step(`${who} signs in`, signIn(who, password), (s, j) => { s[who] = j.token; }), 200, `${who} signs in`);
await staff(200, 'me', 'GET', 'me'); await staff(200, 'step up', 'POST', 'step-up', { password });

// ── who may
for (const [name, headers] of Object.entries({ nobody: { 'x-store-id': process.env.STORE_ID }, 'a wrong token': { ...owner, authorization: 'Bearer no' }, 'a cookie without its token': { 'x-store-id': process.env.STORE_ID, cookie: (s) => `sr_admin=${s.admin}` } })) {
  await step(`${name} reads`, get('/v1/admin/products', { headers })); await step(`${name} writes`, post('/v1/admin/products', { name: 'X' }, { headers }));
}
want(await step('a cookie with its token', post('/v1/admin/locations', { name: 'Back room', code: 'back' }, { headers: { ...owner, authorization: null, cookie: (s) => `sr_admin=${s.admin}; sr_csrf=c5`, 'x-csrf-token': 'c5' } }), (s, j) => { s.room = j.id; }), 200, 'cookie');
await staff(403, 'a reader writes', 'POST', 'products', { name: 'X' }, undefined, reader); await staff(200, 'a reader reads', 'GET', 'products', undefined, undefined, reader);
await staff(403, 'a clerk changes settings', 'PATCH', 'settings/store', { name: 'X' }, undefined, clerk);
await step('preflight', () => ({ method: 'OPTIONS', path: '/v1/admin/products', headers: { origin: 'http://localhost:4300', 'access-control-request-method': 'PATCH' } }));
await step('foreign origin', get('/v1/admin/products', { headers: { ...owner, origin: 'https://evil.example' } })); await step('HEAD', () => ({ method: 'HEAD', path: '/v1/admin/products', headers: owner }));
for (const [name, body] of [['not JSON', '{'], ['a list', '[]'], ['too large', JSON.stringify({ name: 'x'.repeat(2.2e6) })], ['an empty object', '{}']]) await step(`product: ${name}`, () => ({ method: 'POST', path: '/v1/admin/products', body, headers: owner }));

// ── a product
await staff(200, 'products', 'GET', 'products?q=in-stock', undefined, (s, j) => { s.tee = j.items?.[0]?.id; });
await staff(200, 'product', 'GET', (s) => `products/${s.tee}`, undefined, (s, j) => { s.v = (j.variants ?? [])[0]?.id; s.at = j.updatedAt; });
await staff(200, 'edit the product', 'PATCH', (s) => `products/${s.tee}`, { name: 'Renamed & <b>tee</b>', description: 'Now with "words"', seoTitle: 'T' }); await shop(200, 'the new name', 'catalog/products/e2e-in-stock-tee');
await step('an edit of what was seen before', (s) => ({ method: 'PATCH', path: `/v1/admin/products/${s.tee}`, body: { name: 'Late', expectedUpdatedAt: '2020-01-01T00:00:00.000Z' }, headers: owner }));
await staff(200, 'edit the price', 'PATCH', (s) => `variants/${s.v}`, { price: 2600, salePrice: 2400 }); await shop(200, 'the new price', 'catalog/products/e2e-in-stock-tee');
await staff(404, 'no such product', 'GET', 'products/00000000-0000-4000-8000-000000000000'); await step('a malformed id', get('/v1/admin/products/nonsense', { headers: owner }));
await staff(200, 'a new product', 'POST', 'products', { name: 'Journey Cap', slug: 'journey-cap', status: 'active' }, id('cap'));
await staff(200, 'its variant', 'POST', (s) => `products/${s.cap}/variants`, { sku: 'CAP-1', name: 'Cap', price: 1500, onHand: 4 }, id('capv')); await shop(200, 'the cap', 'catalog/products/journey-cap');
await staff(200, 'an option group', 'POST', (s) => `products/${s.cap}/option-groups`, { name: 'Size', values: ['S', 'M'] }); await staff(200, 'options', 'GET', (s) => `products/${s.cap}/options`);
await staff(200, 'a collection', 'POST', 'collections', { name: 'Hats', published: true }, id('hats')); await staff(200, 'the cap is a hat', 'POST', (s) => `collections/${s.hats}/products`, (s) => ({ productId: s.cap }));
await shop(200, 'the collection', 'collections/hats'); await shop(200, 'all products', 'catalog/products');
await staff(200, 'hide the cap', 'PATCH', (s) => `products/${s.cap}`, { status: 'draft' }); await shop(404, 'the cap is hidden', 'catalog/products/journey-cap'); await staff(200, 'show the cap', 'PATCH', (s) => `products/${s.cap}`, { status: 'active' });

// ── stock: the shop shows each change with the next request
await staff(200, 'the sold-out tee', 'GET', 'products?q=out-of-stock', undefined, (s, j) => { s.oos = j.items?.[0]?.id; }); await staff(200, 'its variant', 'GET', (s) => `products/${s.oos}`, undefined, (s, j) => { s.oosv = (j.variants ?? [])[0]?.id; });
for (const n of [3, 0, 2]) { await staff(200, `stock ${n}`, 'PATCH', (s) => `variants/${s.oosv}/stock`, { onHand: n }); await shop(200, `stock ${n}`, 'catalog/products/e2e-out-of-stock-tee/stock'); await shop(200, `product at ${n}`, 'catalog/products/e2e-out-of-stock-tee'); await shop(200, `list at ${n}`, 'catalog/products'); }
await step('stock that somebody else changed', (s) => ({ method: 'PATCH', path: `/v1/admin/variants/${s.oosv}/stock`, body: { onHand: 9, expectedOnHand: 7 }, headers: owner }));
await staff(200, 'adjust', 'POST', (s) => `variants/${s.oosv}/stock/adjust`, { delta: -2, reason: 'damaged' }); await shop(200, 'after the adjustment', 'catalog/products/e2e-out-of-stock-tee/stock');
await staff(200, 'incoming', 'PATCH', (s) => `variants/${s.oosv}/incoming`, { incoming: 5, backorderLabel: 'Ships in March' }); await shop(200, 'with 5 on the way', 'catalog/products/e2e-out-of-stock-tee/stock');
await staff(200, 'receive', 'POST', (s) => `variants/${s.oosv}/stock/receive`, { quantity: 5 }); await shop(200, 'received', 'catalog/products/e2e-out-of-stock-tee/stock');
await staff(200, 'many at once', 'PATCH', 'variants/stock/bulk', (s) => ({ items: [{ id: s.v, onHand: 40 }, { id: s.oosv, onHand: 6 }] })); await shop(200, 'the tee at 40', 'catalog/products/e2e-in-stock-tee/stock');
await staff(200, 'history', 'GET', (s) => `variants/${s.oosv}/stock/history`); await staff(200, 'movements', 'GET', (s) => `variants/${s.oosv}/movements`); await staff(200, 'inventory', 'GET', 'inventory'); await staff(200, 'stock tree', 'GET', 'stock/tree'); await staff(200, 'locations', 'GET', 'locations');

// ── orders
const to = { fullName: 'Synthetic Buyer', line1: '1 Test St', city: 'Austin', province: 'TX', postalCode: '78701', country: 'US' };
async function buy(name, sku, quantity, paid, more = {}) {
  want(await step(`shop: ${name}: checkout`, () => ({ method: 'POST', path: '/v1/shop/checkout', body: { items: [{ sku, quantity }], shippingMethodCode: 'e2e-flat', shippingAddress: to, email: `${name}@example.com`, ...more } }), (s, j) => { s[name] = j.code; s[name + 'Rt'] = j.receiptToken; }), 200, name);
  if (paid) want(await step(`shop: ${name}: pay`, (s) => ({ method: 'POST', path: `/v1/shop/orders/${s[name]}/gateway-payment`, body: { method: 'nmi', token: 'synthetic-token' }, headers: { 'idempotency-key': `pay-${name}`, 'x-receipt-token': s[name + 'Rt'] } })), 200, `${name} pays`);
}
const order = (name) => shop(200, `${name}'s order`, (s) => `orders/${s[name]}?rt=${s[name + 'Rt']}`);
await buy('whole', 'E2E-INSTOCK-1', 2, true); await buy('parts', 'CAP-1', 3, true); await buy('unpaid', 'CAP-1', 1, false); await shop(200, 'one cap is held', 'catalog/products/journey-cap/stock');
await staff(200, 'open orders', 'GET', 'fulfillment/open-orders');
await staff(200, 'ship the order', 'POST', (s) => `orders/${s.whole}/fulfill`, { state: 'Shipped', trackingCode: '1Z999AA10123456784', carrier: 'UPS' }); await order('whole');
await shop(200, 'track it', (s) => `track?code=${s.whole}&email=whole@example.com`); await step('ship it again', (s) => ({ method: 'POST', path: `/v1/admin/orders/${s.whole}/fulfill`, body: { state: 'Shipped' }, headers: owner }));
await step('ship an unpaid order', (s) => ({ method: 'POST', path: `/v1/admin/orders/${s.unpaid}/fulfill`, body: { state: 'Shipped' }, headers: owner }));
await staff(200, 'cancel the unpaid order', 'POST', (s) => `orders/${s.unpaid}/cancel`, {}); await shop(200, 'its cap is back', 'catalog/products/journey-cap/stock'); await order('unpaid');
await staff(200, 'import tracking', 'POST', 'import-tracking', (s) => ({ rows: [{ code: s.parts, tracking: '9400100000000000000000', carrier: 'USPS' }, { code: 'none', tracking: '1' }] })); await order('parts'); await staff(200, 'recent imports', 'GET', 'import-tracking/recent');
await staff(200, 'refund', 'POST', (s) => `orders/${s.whole}/refund`, { amount: 500, reason: 'scratched', idempotencyKey: 'adm-1' }); await order('whole'); await step('the same refund again', (s) => ({ method: 'POST', path: `/v1/admin/orders/${s.whole}/refund`, body: { amount: 500, reason: 'scratched', idempotencyKey: 'adm-1' }, headers: owner }));
await step('more than was paid', (s) => ({ method: 'POST', path: `/v1/admin/orders/${s.whole}/refund`, body: { amount: 9999999, reason: 'x', idempotencyKey: 'adm-2' }, headers: owner }));
await staff(200, 'an order by phone', 'POST', 'draft-orders', { items: [{ sku: 'E2E-INSTOCK-1', quantity: 1 }], email: 'phone@example.com', shippingAddress: to, markPaid: true }, (s, j) => { s.phone = j.code; });
await staff(200, 'the orders', 'GET', 'orders'); await staff(200, 'their tabs', 'GET', 'orders/tab-counts'); for (const name of ['whole', 'parts', 'phone']) await staff(200, `order ${name}`, 'GET', (s) => `orders/${s[name]}`);
for (const page of ['invoice', 'packing-slip']) await staff(200, page, 'GET', (s) => `orders/${s.whole}/${page}`);
await staff(200, 'trash', 'POST', 'orders/bulk-soft-delete', (s) => ({ codes: [s.unpaid, 'none'] })); await staff(200, 'purge', 'POST', 'orders/bulk-purge', (s) => ({ codes: [s.unpaid, s.whole] })); await staff(200, 'abandoned carts', 'GET', 'abandoned-carts');

// ── settings: the shop shows them with the next request
await shop(200, 'config before', 'config');
await staff(200, 'settings', 'GET', 'settings/store'); await staff(200, 'rename the store', 'PATCH', 'settings/store', { name: 'Journey & Sons', taxRate: 825 }); await shop(200, 'config', 'config');
await staff(200, 'identity', 'PATCH', 'settings/identity', { storeName: 'Journey', colors: { primary: '#112233' } }); await shop(200, 'identity', 'identity');
await staff(409, 'a hostname that is taken', 'PATCH', 'settings/store', { name: 'Not saved', hostnames: ['taken.example.org'] }); await staff(200, 'settings unchanged', 'GET', 'settings/store');
await staff(200, 'a shipping method', 'POST', 'shipping-methods', { code: 'express', name: 'Express', calculator: { flat: 1500 } }, id('express')); await staff(409, 'its code again', 'POST', 'shipping-methods', { code: 'express', name: 'Again' }); await shop(200, 'shipping methods', 'shipping-methods?country=US&subtotal=2500');
await staff(200, 'nothing changes', 'PATCH', (s) => `shipping-methods/${s.express}`, {}); await staff(200, 'switch it off', 'PATCH', (s) => `shipping-methods/${s.express}`, { enabled: false }); await shop(200, 'without it', 'shipping-methods?country=US&subtotal=2500');
await staff(200, 'a tax zone', 'POST', 'tax-zones', { name: 'Texas', countries: ['us'], rate: 825 }); await step('taxed', post('/v1/shop/cart/estimate', { items: [{ sku: 'E2E-INSTOCK-1', quantity: 1 }], shipCountry: 'US', shippingMethodCode: 'e2e-flat' }));
await staff(200, 'a currency', 'PUT', 'currency-rates/EUR', { rate: 9200 }); await shop(200, 'currencies', 'currencies'); await staff(400, 'too large a rate', 'PUT', 'currency-rates/EUR', { rate: 2147483648 });
await staff(400, 'a webhook into this network', 'POST', 'webhooks', { url: 'http://127.0.0.1/hook', topics: ['*'] }); await staff(200, 'a webhook', 'POST', 'webhooks', { url: 'http://93.184.216.34/hook', topics: ['catalog.product_changed'] }, id('hook')); await staff(400, 'without topics', 'PATCH', (s) => `webhooks/${s.hook}`, { topics: [] }); await staff(200, 'webhooks', 'GET', 'webhooks');
await staff(200, 'payment keys', 'PUT', 'payments/settings/stripe/test', { fields: { secretKey: 'sk_test_synthetic0001', webhookSecret: 'whsec_synthetic0002' } }); await staff(200, 'payment settings', 'GET', 'payments/settings'); await staff(200, 'a refused key', 'POST', 'payments/settings/stripe/test/verify');
await staff(200, 'order numbers', 'PATCH', 'settings/order-numbering', { prefix: 'J-', minDigits: 5 }); await staff(200, 'order numbering', 'GET', 'settings/order-numbering');
await staff(200, 'a colleague', 'POST', 'staff', { email: 'colleague@example.com', role: 'staff', password: 'a long Passw0rd phrase' }, (s, j) => { s.colleague = j.adminUserId ?? j.id; }); await staff(200, 'staff', 'GET', 'staff'); await staff(200, 'permissions', 'PUT', (s) => `staff/${s.colleague}/permissions`, { permissions: { refunds: true } }); await staff(200, 'they leave', 'DELETE', (s) => `staff/${s.colleague}`);
await staff(200, 'preferences', 'PUT', 'preferences/export', { value: { columns: ['code', 'total'] } }); await staff(200, 'preference', 'GET', 'preferences/export');

// ── marketing
await staff(200, 'a discount', 'POST', 'discounts', { code: 'CAPS20', type: 'percentage', value: 20 }, id('caps')); await step('shop: with the discount', post('/v1/shop/cart/estimate', { items: [{ sku: 'CAP-1', quantity: 1 }], shipCountry: 'US', shippingMethodCode: 'e2e-flat', couponCodes: ['CAPS20'] }));
await staff(200, 'change it', 'PATCH', (s) => `discounts/${s.caps}`, { value: 30, endsAt: '2030-01-01' }); await staff(400, 'an unreadable day', 'PATCH', (s) => `discounts/${s.caps}`, { endsAt: 'soon' }); await staff(200, 'discounts', 'GET', 'discounts'); await staff(200, 'delete it', 'DELETE', (s) => `discounts/${s.caps}`);
await staff(200, 'a gift card', 'POST', 'gift-cards', { balance: 5000, code: 'JOURNEY-CARD' }, id('card')); await shop(200, 'the card', 'gift-card/JOURNEY-CARD'); await staff(400, 'below zero', 'POST', 'gift-cards', { balance: -1 }); await staff(200, 'take some', 'PATCH', (s) => `gift-cards/${s.card}`, { adjust: -1000 }); await shop(200, 'the card after', 'gift-card/JOURNEY-CARD');
await staff(200, 'credit', 'POST', 'account-credit/issue', { email: 'whole@example.com', amountCents: 1000, issuanceKey: 'journey-credit-1', reason: 'goodwill' }); await staff(200, 'credits', 'GET', 'account-credit');
await staff(200, 'points', 'PUT', 'loyalty/settings', { enabled: true, earnRatePerDollar: 1, pointsPerDollarOff: 100, minRedeemPoints: 0, maxRedeemPercentOfSubtotal: null, expiryDays: null }); await staff(200, 'points summary', 'GET', 'loyalty/summary');
await staff(200, 'subscribers', 'GET', 'subscribers'); await staff(200, 'the export', 'GET', 'subscribers/export'); await staff(200, 'waiting list', 'GET', 'waitlist/report'); await staff(200, 'an affiliate', 'POST', 'affiliates', { email: 'partner@example.com' }); await staff(200, 'affiliates', 'GET', 'affiliates');

// ── reviews, pages and images
await staff(200, 'review settings', 'PUT', 'reviews-settings', { enabled: true, allowGuests: true, autoApprove: false, requirePurchase: false });
await step('shop: a review', (s) => ({ method: 'POST', path: '/v1/shop/catalog/products/e2e-in-stock-tee/reviews', body: { rating: 5, body: 'I would buy this again.', name: 'Bo', email: 'whole@example.com', orderCode: s.whole } }), id('review'));
await staff(200, 'reviews', 'GET', 'reviews'); await staff(200, 'approve it', 'POST', (s) => `reviews/${s.review}/approve`); await staff(200, 'answer it', 'PUT', (s) => `reviews/${s.review}/reply`, { reply: 'Thank you' }); await shop(200, 'reviews', 'catalog/products/e2e-in-stock-tee/reviews');
await staff(200, 'a post', 'POST', 'blog', { title: 'Hello', body: '<p>World</p>', isPublished: true }, id('post')); await shop(200, 'the blog', 'blog'); await shop(200, 'the post', 'blog/hello'); await staff(200, 'posts', 'GET', 'blog');
await staff(200, 'SEO', 'PATCH', 'seo/config', { siteUrl: 'https://journey.example', robotsDisallow: ['/secret'] }); await shop(200, 'robots', 'seo/robots.txt'); await shop(200, 'sitemap', 'seo/sitemap-products.xml');
const png = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');
const upload = (file, type) => { const b = 'synthetic-boundary', body = Buffer.concat([Buffer.from(`--${b}\r\nContent-Disposition: form-data; name="file"; filename="a"\r\nContent-Type: ${type}\r\n\r\n`), file, Buffer.from(`\r\n--${b}\r\nContent-Disposition: form-data; name="alt"\r\n\r\nA dot\r\n--${b}--\r\n`)]);
  return () => ({ method: 'POST', path: '/v1/admin/assets', body, headers: { ...owner, 'content-type': `multipart/form-data; boundary=${b}` } }); };
want(await step('an image', upload(png, 'image/png'), id('image')), 201, 'upload'); await step('not an image', upload(Buffer.from('hello'), 'image/png')); await step('a large file that is no image', upload(Buffer.alloc(3 << 20), 'image/png'));
await step('an upload by a reader', () => ({ ...upload(png, 'image/png')(), headers: { ...reader, 'content-type': 'multipart/form-data; boundary=synthetic-boundary' } }));
await staff(200, 'images', 'GET', 'assets'); await staff(200, 'show it', 'POST', (s) => `products/${s.cap}/assets`, (s) => ({ assetId: s.image })); await shop(200, 'the cap with its image', 'catalog/products/journey-cap'); await step('delete an image in use', (s) => ({ method: 'DELETE', path: `/v1/admin/assets/${s.image}`, headers: owner }));

// ── reports, and the record of it all
for (const p of ['dashboard', 'reports/sales', 'reports/top-products', 'reports/top-customers', 'reports/metrics', 'search?q=whole', 'customers', 'export/products.csv', 'export/customers.csv', 'export/orders', 'export/orders/columns', 'order-export/count', 'warehouse', 'returns', 'disputes', 'payment-reconciliation']) await staff(200, p, 'GET', p);

// ── accounts and the installation
for (const p of ['me', '2fa', 'passkeys', 'agents', 'settings/security', 'system/checklist']) await staff(200, p, 'GET', p);
for (const p of ['capabilities', 'branding']) want(await step(p, get('/v1/admin/' + p)), 200, p);
await step('setup is closed', get('/v1/setup/status'));
await staff(200, 'register a device', 'POST', 'devices', { token: 'journey-device-0123456789abcdef0123456789' }); await staff(200, 'unregister it', 'DELETE', 'devices/journey-device-0123456789abcdef0123456789');
await staff(200, 'the audit log', 'GET', 'activity?limit=200');
await staff(200, 'sign out', 'POST', 'logout', undefined, undefined, reader); await staff(401, 'after signing out', 'GET', 'me', undefined, undefined, reader);
finish();
