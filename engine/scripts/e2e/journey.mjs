/** Walks one shopper through both engines over real sockets, in lockstep, and compares every answer: status, contract
 *  headers and body bytes. Values an engine makes up (ids, tokens, the time) are named by the order in which that engine
 *  first showed them, so a value that turns up in the wrong place still differs.
 *  Usage: journey.mjs <baseTS> <baseGo>. The arms must run on identical databases seeded with journey.sql. */
import { finish, get, post, step, want } from './lockstep.mjs';

// ── probes and transport
for (const p of ['/v1/health', '/v1/openapi.json', '/.well-known/apple-app-site-association', '/v1/maintenance', '/v1/readyz', '/v1/internal/metrics', '/v1/nowhere', '/', '/v1/shop/cart']) await step(p, get(p));
for (const [name, o] of Object.entries({ HEAD: { method: 'HEAD' }, 'PUT on a GET route': { method: 'PUT' }, 'own origin': { headers: { origin: 'http://phase0-shop.localhost' } }, 'foreign origin': { headers: { origin: 'https://evil.example' } },
  preflight: { method: 'OPTIONS', headers: { origin: 'http://phase0-shop.localhost', 'access-control-request-method': 'POST', 'x-store-slug': null } }, 'by host': { headers: { 'x-store-slug': null, host: 'phase0-shop.localhost' } },
  'unknown store': { headers: { 'x-store-slug': 'nope' } } })) await step(name, get('/v1/shop/catalog/products', o));

// ── browse
for (const p of ['/v1/shop/config', '/v1/shop/identity', '/v1/shop/catalog/products', '/v1/shop/catalog/products?limit=1&page=2', '/v1/shop/catalog/products?limit=x', '/v1/shop/catalog/products/e2e-in-stock-tee', '/v1/shop/catalog/products/none',
  '/v1/shop/catalog/products/e2e-in-stock-tee/stock', '/v1/shop/catalog/products/e2e-in-stock-tee/reviews', '/v1/shop/catalog/search?q=tee', '/v1/shop/catalog/collections', '/v1/shop/collections/none', '/v1/shop/currencies', '/v1/shop/shipping-methods?country=US&subtotal=2500',
  '/v1/shop/blog', '/v1/shop/blog/none', '/v1/shop/seo/sitemap.xml', '/v1/shop/seo/sitemap-products.xml', '/v1/shop/seo/robots.txt', '/v1/shop/seo/jsonld/organization', '/v1/shop/seo/jsonld/products/e2e-in-stock-tee', '/v1/shop/cache-version', '/v1/shop/feeds/google', '/v1/shop/stripe-key']) await step(p, get(p));

// ── a guest's cart
const A = { sku: 'E2E-INSTOCK-1', quantity: 1 };
want(await step('new cart', post('/v1/shop/cart', { items: [A], email: 'Guest@Example.com' }), (s, j) => { s.cart = j.token; s.rev = j.revision; }), 200, 'new cart');
await step('estimate', post('/v1/shop/cart/estimate', { items: [{ ...A, quantity: 3 }, { sku: 'E2E-OOS-1', quantity: 1 }], shipCountry: 'US', shippingMethodCode: 'e2e-flat' }));
await step('add', (s) => ({ method: 'PATCH', path: `/v1/shop/cart/${s.cart}/lines`, body: { lines: [A] } }), (s, j) => { s.rev = j.revision; });
await step('stale change', (s) => ({ method: 'PATCH', path: `/v1/shop/cart/${s.cart}/lines`, body: { lines: [A], expectedRevision: 0 } }));
await step('coupon', (s) => ({ method: 'PATCH', path: `/v1/shop/cart/${s.cart}/lines`, body: { lines: [], couponCodes: ['save10'], expectedRevision: s.rev } }), (s, j) => { s.rev = j.revision; });
await step('cart with shipping', (s) => ({ method: 'GET', path: `/v1/shop/cart/${s.cart}?includeShippingMethods=1&shipCountry=US` }));
await step('express quote', (s) => ({ method: 'POST', path: `/v1/shop/cart/${s.cart}/express-quote`, body: { country: 'US' } }));

// ── checkout
const to = { fullName: 'Synthetic Buyer', line1: '1 Test St', city: 'Austin', province: 'TX', postalCode: '78701', country: 'US' };
const order = (s, o = {}) => ({ items: [A], cartToken: s.cart, expectedRevision: s.rev, email: 'guest@example.com', shippingAddress: to, shippingMethodCode: 'e2e-flat', ...o });
const checkout = (o, headers) => (s) => ({ method: 'POST', path: '/v1/shop/checkout', body: order(s, o), headers });
await step('not checked out yet', (s) => ({ method: 'GET', path: `/v1/shop/cart/${s.cart}/checkout` }));
await step('no revision', checkout({ expectedRevision: undefined })); await step('stale', checkout({ expectedRevision: 0 })); await step('bad address', checkout({ shippingAddress: { ...to, postalCode: 'x' } }));
await step('no shipping method', checkout({ shippingMethodCode: undefined }));
want(await step('checkout', checkout({ couponCodes: ['save10'] }, { 'idempotency-key': 'j1' }), (s, j) => { s.code = j.code; s.rt = j.receiptToken; }), 200, 'checkout');
await step('replay', checkout({ couponCodes: ['save10'] }, { 'idempotency-key': 'j1' })); await step('other body, same key', checkout({ email: 'x@example.com' }, { 'idempotency-key': 'j1' })); await step('same cart again', checkout({}));
await step('recover', (s) => ({ method: 'GET', path: `/v1/shop/cart/${s.cart}/checkout` }));
for (const [name, q] of [['order', (s) => `?rt=${s.rt}`], ['order without its token', () => ''], ['order with a wrong token', () => '?rt=nope']]) for (const tail of ['', '/state']) await step(name + tail, (s) => ({ method: 'GET', path: `/v1/shop/orders/${s.code}${tail}${q(s)}` }));
await step('sold out', post('/v1/shop/checkout', { items: [{ sku: 'E2E-OOS-1', quantity: 1 }], shippingMethodCode: 'e2e-flat', shippingAddress: to }));
want(await step('free with a gift card', post('/v1/shop/checkout', { items: [A], shippingMethodCode: 'e2e-flat', shippingAddress: to, email: 'gift@example.com', giftCardCode: 'JOURNEY' }), (s, j) => { s.gift = j.code; s.giftRt = j.receiptToken; }), 200, 'gift card checkout');
await step('paid order', (s) => ({ method: 'GET', path: `/v1/shop/orders/${s.gift}?rt=${s.giftRt}` })); await step('gift card', get('/v1/shop/gift-card/JOURNEY'));
await step('track', (s) => ({ method: 'GET', path: `/v1/shop/track?code=${s.gift}&email=gift@example.com` }));

// ── one address that tries too often
for (let i = 0; i < 12; i++) await step(`checkout from one address, ${i}`, post('/v1/shop/checkout', { items: [{ sku: 'E2E-OOS-1', quantity: 1 }] }, { headers: { 'x-real-ip': '203.0.113.9' } }));

// ── payment
const pay = (token, key, rt) => (s) => ({ method: 'POST', path: `/v1/shop/orders/${s.code}/gateway-payment`, body: { method: 'nmi', token }, headers: { 'idempotency-key': key, 'x-receipt-token': rt ?? s.rt } });
await step('pay without permission', pay('synthetic-token', 'p0', 'nope')); await step('unknown method', (s) => ({ method: 'POST', path: `/v1/shop/orders/${s.code}/pay`, body: { method: 'zzz' }, headers: { 'x-receipt-token': s.rt } }));
want(await step('pay', pay('synthetic-token', 'p1')), 200, 'pay'); await step('pay again', pay('synthetic-token', 'p1')); await step('pay once more', pay('synthetic-token', 'p2'));
await step('order after payment', (s) => ({ method: 'GET', path: `/v1/shop/orders/${s.code}?rt=${s.rt}` })); await step('reopen a paid cart', (s) => ({ method: 'POST', path: `/v1/shop/cart/${s.cart}/reopen` }));

// ── an account
await step('login, unknown', post('/v1/shop/auth/login', { email: 'who@example.com', password: 'x' })); await step('not signed in', get('/v1/shop/auth/me'));
want(await step('register', post('/v1/shop/auth/register', { email: 'journey@example.com', password: 'a long Passw0rd phrase', firstName: 'Jo' })), 200, 'register');
await step('me', get('/v1/shop/auth/me', { signedIn: true })); await step('address', post('/v1/shop/account/addresses', to, { signedIn: true })); await step('addresses', get('/v1/shop/account/addresses', { signedIn: true }));
await step('their cart', post('/v1/shop/cart', { items: [A] }, { signedIn: true }), (s, j) => { s.cart = j.token; s.rev = j.revision; }); await step('merge', (s) => ({ method: 'POST', path: `/v1/shop/cart/${s.cart}/merge?expectedRevision=${s.rev}`, signedIn: true }), (s, j) => { s.rev = j.revision ?? s.rev; });
await step('their order', (s) => ({ method: 'POST', path: '/v1/shop/checkout', body: order(s, { email: 'journey@example.com' }), signedIn: true }), (s, j) => { s.mine = j.code; });
await step('orders', get('/v1/shop/account/orders', { signedIn: true })); await step('order by session', (s) => ({ method: 'GET', path: `/v1/shop/orders/${s.mine}`, signedIn: true })); await step('points', get('/v1/shop/account/loyalty', { signedIn: true }));
await step('no CSRF token', (s) => ({ method: 'POST', path: '/v1/shop/checkout', body: order(s), headers: { cookie: 'sr_cust=x' } })); await step('logout', post('/v1/shop/auth/logout', {}, { signedIn: true })); await step('me, signed out', get('/v1/shop/auth/me', { signedIn: true }));

// ── what is not a well-formed request
for (const [name, o] of Object.entries({ 'not JSON': { body: '{' }, 'no body': {}, text: { body: 'a', headers: { 'content-type': 'text/plain' } }, 'too many units': { body: { items: [{ ...A, quantity: 10000 }] } }, 'an empty key': { body: { items: [A] }, headers: { 'idempotency-key': '' } }, 'too large': { body: JSON.stringify({ a: 'x'.repeat(2.2e6) }) } }))
  await step(name, () => ({ method: 'POST', path: '/v1/shop/checkout', ...o }));

// ── staff
const staff = { authorization: 'Bearer journey-admin', 'x-store-id': process.env.STORE_ID };
await step('admin, anonymous', get('/v1/admin/returns')); await step('admin, bad session', get('/v1/admin/returns', { headers: { authorization: 'Bearer no' } }));
for (const p of ['/v1/admin/returns', '/v1/admin/disputes', '/v1/admin/payment-reconciliation', '/v1/admin/licenses', '/v1/admin/subscriptions', '/v1/admin/payment-archives']) await step(p, get(p, { headers: staff }));
want(await step('refund', (s) => ({ method: 'POST', path: `/v1/admin/orders/${s.code}/refund`, body: { amount: 100, reason: 'journey', idempotencyKey: 'r1' }, headers: staff })), 200, 'refund'); await step('order after the refund', (s) => ({ method: 'GET', path: `/v1/shop/orders/${s.code}?rt=${s.rt}` }));
finish();
