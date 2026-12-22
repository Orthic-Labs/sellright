/** Generator for internal/adminsettings: random settings requests by every kind of staff over two shops. FUZZ_MANAGED=1 makes a
 *  second corpus in which the server's configuration holds the credentials. */
import { expect, test, vi } from 'vitest';
import Stripe from 'stripe';

const managed = vi.hoisted(() => {
  if (!process.env.FUZZ_MANAGED) return false;
  const seed = Number(process.env.FUZZ_SEED ?? 1), store = (n: number) => { const base = (seed * 1000 + n + 2 * 0x40000000).toString(16).padStart(8, '0'); return `ada00001-${base.slice(0, 4)}-4000-8000-${base.slice(4)}00000001`; };
  const accounts = Array.from({ length: Number(process.env.FUZZ_N ?? 6) }, (_, n) => [{ accountId: 'main', storeId: store(n), method: 'nmi', mode: 'live', securityKey: 'synthetic' }, { accountId: 'main', storeId: store(n), method: 'sezzle', mode: 'test', publicKey: 'p', privateKey: 'q' }]).flat();
  Object.assign(process.env, { SMTP_HOST: 'relay.example.com', STRIPE_SECRET_KEY_TEST: 'sk_test_managed0001', STRIPE_WEBHOOK_SECRET: 'whsec_managed', STRIPE_SECRET_KEY_LIVE: 'sk_live_managed0002', ADMIN_PUBLIC_URL: 'https://admin.example.com/', GATEWAY_ACCOUNTS_JSON: JSON.stringify(accounts) });
  return true;
});

import { buildHttpApp } from '../src/app.js';
import { _setRateLimitBackendForTest, createMemoryRateLimitBackend } from '../src/auth/rate-limit-backend.js';
import { hashPassword } from '../src/auth/password.js';
import { sealTotpSecret } from '../src/auth/totp-secret.js';
import { encryptSecret, last4 } from '../src/security/secret-crypto.js';
import { _setPurgeRetryPolicyForTest } from '../src/cache/purge-hook.js';
import { askProvider, calls, chance, generate, insert, int, json, net, pick, provider, sha, stubFetch, texts, type Send } from './admincatalog-lib.vec.js';

vi.mock('node:dns/promises', async (real) => ({ ...(await real<object>()), lookup: async (host: string) => {
  if (host.startsWith('missing.')) throw Object.assign(new Error('getaddrinfo ENOTFOUND'), { code: 'ENOTFOUND' });
  return [{ address: host.startsWith('inside.') ? '10.0.0.7' : '93.184.216.34', family: 4 }];
} }));
vi.mock('../src/store-context.js', async (real) => { const m = await real<any>(); return { ...m, broadcastStoreCacheInvalidation: async (slug: string) => { calls.push(['store', slug]); await m.broadcastStoreCacheInvalidation(slug); } }; });
vi.mock('../src/payments/stripe-client.js', async (real) => ({ ...(await real<object>()), newStripeClient: (key: string) => new Stripe(key, { apiVersion: '2026-08-26.dahlia' as never, maxNetworkRetries: 1, httpClient: Stripe.createFetchHttpClient(async (url: any, init: any) => askProvider(String(url), init)) }) }));
const hidden = (s: string) => s.replace(/(accept-invite\?token=)[0-9a-f]{64}/g, '$1<hash>');
vi.mock('../src/email/mailer.js', async (real) => ({ ...(await real<object>()), invalidateStoreTransport: (id: string) => { calls.push(['forget', id]); }, sendEmail: async (m: any, store?: string) => {
  calls.push(['mail', store ?? '', m.to, m.from ?? '', m.subject, hidden(m.text), sha(hidden(m.html))]);
  if (net.mode === 'throw') throw new Error('synthetic');
  return net.mode === 'ok' ? { delivered: true } : { delivered: false, reason: 'smtp_not_configured' };
} }));
vi.mock('../src/email/smtp-settings.js', async (real) => ({ ...(await real<object>()), sendTestEmail: async (o: any, to: string) => {
  calls.push(['mailtest', o.host, o.port, o.secure, o.user ?? '', o.pass ?? '', to]);
  return net.mode === 'ok' ? { delivered: true } : { delivered: false, error: 'The SMTP server refused the message' };
} }));

test('adminsettings', async () => {
  stubFetch(); _setPurgeRetryPolicyForTest({ backoffBaseMs: 1 });
  const app = buildHttpApp(), password = 'correct horse battery', passwordHash = await hashPassword(password);
  await generate('adminsettings', 6, app, () => _setRateLimitBackendForTest(createMemoryRateLimitBackend()), async (w, seed, ask, note) => {
    if (managed) note({ managed: process.env.GATEWAY_ACCOUNTS_JSON });
    const sql = [...w.sql], base = w.slugA.slice(4, 12), own = `https://store.example.com/v1/webhooks/stripe`, live = managed ? 'sk_live_managed0002' : 'sk_live_synthetic0002';
    const shops = [w.a, w.b], ids = { ship: [] as string[], zone: [] as string[], hook: [] as string[], staff: [] as string[] };
    let words = 0, made = 0;
    provider.answer = ({ host, method, path, body }) => {
      const J = (v: unknown, status = 200) => ({ status, body: JSON.stringify(v) }), refusal = (m: string, status = 400) => J({ error: { type: 'invalid_request_error', message: m } }, status);
      if (host === 'api.stripe.com') {
        if (chance(0.2)) return pick([refusal('Invalid API Key provided: sk_****0001', 401), refusal('no such permission', 403), refusal('slow down', 429), refusal('Invalid domain', 400), refusal('trouble', 500), refusal('busy elsewhere', 409), { status: 200, body: '<html>stack trace</html>' }, { status: 0, body: '' }]);
        if (path === '/v1/balance') return J({ object: 'balance' });
        if (path.startsWith('/v1/webhook_endpoints')) {
          if (method === 'GET') return J({ object: 'list', data: pick([[], [{ id: 'we_other', url: own, metadata: {} }], ...['test', 'live'].map((m) => [{ id: 'we_x', url: 'https://x.example/', metadata: { sellright_managed: `${w.a}:${m}` } }, { id: 'we_1', url: own, metadata: { sellright_managed: `${w.a}:${m}` } }])]) });
          return method === 'DELETE' ? J({ id: 'we_1', deleted: true }) : J({ id: `we_new${++made}`, url: own, secret: `whsec_synthetic${1000 + made}` });
        }
        const d = (name: string, more: object = {}) => ({ id: 'pmd_1', object: 'payment_method_domain', domain_name: name, enabled: true, apple_pay: { status: 'active' }, google_pay: { status: pick(['active', 'inactive']) }, ...more }), asked = decodeURIComponent(/domain_name=([^&]*)/.exec(path + '&' + body)?.[1] ?? 'shop.example.com');
        if (method === 'GET') return J({ object: 'list', data: pick([[], [d(asked)], [d(asked, { enabled: false })], [d(asked, { apple_pay: { status: 'inactive' } })], [d(asked, { apple_pay: null })], [d('else.example.com')]]) });
        return J(d(asked, pick([{}, { apple_pay: { status: 'inactive' } }])));
      }
      if (/nmi/.test(host)) return pick([{ status: 200, body: '<?xml version="1.0"?><nm_response></nm_response>' }, { status: 200, body: '<NM_RESPONSE>\n</NM_RESPONSE>' }, { status: 200, body: '<nm_response><error_response>Authentication Failed</error_response></nm_response>' }, { status: 200, body: '<nm_response>Invalid Security  Key</nm_response>' }, { status: 200, body: '<!doctype x><nm_response/>' }, { status: 200, body: 'hello' }, { status: 503, body: 'down' }, { status: 0, body: '' }]);
      return pick([J({ token: 'synthetic' }), J({ token: 'synthetic' }), J({}), J({ token: '' }), { status: 401, body: 'no' }, { status: 200, body: '<html>stack trace</html>' }, { status: 200, body: 'null' }, { status: 200, body: '[1]' }, { status: 0, body: '' }]);
    };
    sql.push('UPDATE admin_user SET is_installation_admin = false WHERE is_installation_admin', `UPDATE store SET config = config - 'hostnames' WHERE slug LIKE 'adm-%'`); // both are unique over all stores
    const relay = { preset: 'custom', host: 'smtp.example.com', port: 587, secure: false, user: 'u', from: 'own@example.com' };
    for (const [i, store] of shops.entries()) {
      const config = { ...pick<object>([{}, { payments: { stripe: true, nmi: { enabled: true, live: { verifiedAt: '2024-01-01T00:00:00.000Z' } } } }, { payments: { cod: false, stripe: { enabled: false, mode: 'live', live: { verifiedAt: 'x' } }, sezzle: { sandbox: { a: 1 } } }, stripe: { mode: 'live', other: 1 } }]),
        ...pick<object>([{}, { storefrontUrl: 'https://shop.example.com/x', googleClientId: 'g', auth: { appleServicesId: ' com.example ', appleClientId: false } }, { storefrontUrl: 'https://127.0.0.1', auth: null }]), hostnames: i ? ['b.example.org', ' WWW.Taken.example ', 5] : pick([[], ['shop.example.com', 'www.shop.example.com', 'localhost']]),
        ...pick<object>([{}, { notifications: { order: true, 10: 1, 2: { x: [1.5] } }, identity: { storeName: 'S', colors: { primary: '#000', accent: '#111' } } }, { published: false, previewTokenHash: 'x', identity: null }]), ...pick<object>([{}, { email: { verifiedAt: '2024-01-01T00:00:00.000Z' } }, { email: { smtp: relay, theme: 1 } }, { email: { smtp: { ...relay, user: undefined, from: undefined }, verifiedAt: null } }, { email: { smtp: { ...relay, port: 0 } } }]),
        ...(managed ? { paymentAccounts: pick([{}, { nmi: 'main' }, { nmi: 'main', sezzle: 'main' }, { nmi: 'gone' }]) } : {}) };
      sql.push(`UPDATE store SET config = '${JSON.stringify(config).replaceAll("'", "''")}', tax_rate = ${pick([0, 875])} WHERE id = '${store}'`);
      for (let n = 0; n < (i ? 1 : 3); n++) {
        const s = w.id('10', i * 100 + n), z = w.id('11', i * 100 + n), h = w.id('12', i * 100 + n); ids.ship.push(s); ids.zone.push(z); ids.hook.push(h);
        sql.push(insert('shipping_method', { id: s, store_id: store, code: `code${n}`, name: w.label(), calculator: pick([{ flat: 500 }, { flat: 0, zones: [{ a: 1 }], 7: 'x' }]), enabled: chance(0.7) }), insert('tax_zone', { id: z, store_id: store, name: w.label(), countries: texts(['US', 'CA']), rate: 100 * n, priority: pick([0, 0, 5]), enabled: chance(0.7) }));
        sql.push(insert('webhook_endpoint', { id: h, store_id: store, url: 'https://hook.example.com/' + n, secret: 'y', topics: texts(['order.paid']), created_at: w.time() }), insert('webhook_delivery', { id: w.id('13', i * 100 + n), store_id: store, endpoint_id: h, topic: 'order.paid', payload: { a: 1 }, status: 'delivered', created_at: w.time() }));
      }
      for (const c of ['EUR', 'JPY'].slice(i)) sql.push(insert('currency_rate', { store_id: store, currency: c, rate: 10834, enabled: chance(0.5) }));
      if (chance(0.6)) sql.push(insert('order_number_sequence', { store_id: store, ...pick([{ prefix: 'A-', suffix: '', min_digits: 4, next_number: 7 }, { prefix: '', suffix: '/x', min_digits: 0, next_number: 2000 }]) }));
      for (const [n, code] of ['A-0005', '1500', '1002/x', 'a.b77', 'A-000000000000000000099'].entries()) if (chance(0.6)) sql.push(insert('"order"', { id: w.id('14', i * 100 + n), store_id: store, code, state: 'Paid', created_at: w.time() }));
      const keep = (p: string, mode: string, name: string, value: string, more: object = {}) => { const e = encryptSecret(value, { purpose: `store:${store}:${p}:${mode}:${name}` }); sql.push(insert('store_secret', { id: w.id('15', i * 100 + ++words), store_id: store, provider: p, mode, field: name, key_version: e.v, iv: e.iv, ciphertext: e.ct, auth_tag: e.tag, last4: last4(value), updated_by: 'seed', created_at: w.time(), updated_at: w.time(), ...more })); };
      if (chance(0.6)) keep('stripe', 'test', 'secretKey', pick(['sk_test_synthetic0001', 'sk_live_wrongslot', 'pk_test_wrongkind'])); if (chance(0.5)) keep('stripe', 'live', 'secretKey', 'sk_live_synthetic0002');
      if (chance(0.4)) keep('stripe', 'test', 'webhookSecret', 'whsec_old', { metadata: pick([null, { webhookEndpointId: 'we_1', url: own }, { webhookEndpointId: 'we_gone' }]) });
      if (chance(0.6)) keep('nmi', pick(['test', 'live']), 'securityKey', 'nmi & key=1'); const sez = pick(['sandbox', 'test', 'production', 'live']); if (chance(0.7)) { keep('sezzle', sez, 'publicKey', 'sz_pub_"1"'); if (chance(0.8)) keep('sezzle', sez, 'privateKey', 'sz_priv'); }
      if (chance(0.6)) keep('smtp', 'default', 'authCredential', 'mail pass 9');
    }
    // People: a member of both shops, one with passwords and second factors, invitations in every state, an installation admin.
    const person = (n: number, name: string, o: object = {}, roles: [string, string][] = []) => { const id = w.id('20', n); sql.push(insert('admin_user', { id, email: `${name}-${base}@example.com`, password_hash: passwordHash, created_at: w.time(), ...o })); for (const [s, role] of roles) sql.push(insert('admin_user_store', { admin_user_id: id, store_id: s, role, permissions: pick([null, json({ refunds: true, custom: true, webhooks: false, other: 0 })]) })); return id; };
    const secret = 'synthetic-secret-20c', b32 = (s: string) => { let bits = ''; for (const c of Buffer.from(s)) bits += c.toString(2).padStart(8, '0'); return bits.match(/.{5}/g)!.map((x) => 'ABCDEFGHIJKLMNOPQRSTUVWXYZ234567'[parseInt(x, 2)]).join(''); };
    ids.staff = [person(1, 'pat', {}, [[w.a, 'staff']]), person(2, 'two', {}, [[w.a, 'manager'], [w.b, 'owner']]), person(3, 'co', {}, chance(0.5) ? [[w.a, 'owner']] : [[w.a, 'read_only']]), w.id('2', 1), w.id('2', 2), w.id('2', 3), w.id('2', 6), w.id('2', 7), w.id('2', 8)];
    const outside = person(4, 'outside'), sealed = person(5, 'sealed', { totp_secret: sealTotpSecret(w.id('20', 5), b32(secret)) }), nopass = person(6, 'nopass', { password_hash: null });
    if (chance(0.5)) sql.push(`UPDATE admin_user SET is_installation_admin = true, recovery_kit_downloaded_at = ${pick(['NULL', "'2024-01-01'", "'2024-01-01'"])} WHERE id = '${w.id('2', 1)}'`);
    sql.push(insert('admin_recovery_code', { id: w.id('21', 1), admin_user_id: sealed, code_hash: sha('sellright-recovery:abcdefghijklmnop') }), insert('admin_recovery_code', { id: w.id('21', 2), admin_user_id: sealed, code_hash: sha('sellright-recovery:usedusedusedused'), used_at: '2024-01-01' }));
    for (const [n, id, s] of [[1, outside, 'outside'], [2, ids.staff[0]!, 'pat']] as const) { sql.push(insert('session', { id: w.id('22', n), admin_user_id: id, token_hash: sha(`synthetic-${base}-${s}`), expires_at: '2099-01-01' })); w.who[s] = { cookie: `sr_admin=synthetic-${base}-${s}; sr_csrf=c5`, 'x-csrf-token': 'c5' }; w.who[s + 'Forged'] = { cookie: `sr_admin=synthetic-${base}-${s}; sr_csrf=c5` }; w.who[s + 'Bearer'] = { authorization: `Bearer synthetic-${base}-${s}` }; }
    const invites: [string, string, object][] = [['new', `new-${base}@example.com`, {}], ['newer', `newer-${base}@example.com`, { role: 'owner' }], ['outside', `outside-${base}@example.com`, { role: 'manager' }], ['sealed', `sealed-${base}@example.com`, {}], ['sealed2', `sealed-${base}@example.com`, { store_id: w.b }], ['nopass', `nopass-${base}@example.com`, {}], ['pat', `pat-${base}@example.com`, { role: 'owner' }], ['agent', `agent-${base}@example.com`, {}], ['old', `old-${base}@example.com`, { expires_at: '2024-01-01' }], ['used', `used-${base}@example.com`, { accepted_at: '2024-01-02' }]];
    for (const [n, [t, email, o]] of invites.entries()) sql.push(insert('staff_invite', { id: w.id('23', n), store_id: w.a, email, role: 'staff', token_hash: sha(`invite-${base}-${t}`), expires_at: '2099-01-01', created_at: w.time(), ...o }));
    sql.push(insert('admin_device_token', { id: w.id('24', 1), admin_user_id: ids.staff[0], store_id: w.a, token: `device-${base}` }), insert('admin_preference', { store_id: w.a, admin_user_id: w.id('2', 1), key: 'export', value: { b: 1, a: [2] } }));
    await seed(sql);

    const who = () => pick(['owner', 'owner', 'owner', 'owner', 'owner', 'manager', 'manager', 'staff', 'payer', 'both', 'agent', 'reader', 'other', 'nobody', 'forged', 'patBearer']);
    const id = (list: string[]) => pick([...list, ...list, w.id('ff', 1), 'nonsense']), mode = () => pick(['test', 'live', 'sandbox', 'production', 'live', 'test', 'nope']), text = () => pick(['Name', ' Spaced ', '', 'x'.repeat(300), 5, null]);
    const mail = () => pick([`fresh${int(1, 9)}-${base}@example.com`, `Fresh-${base}@Example.com `, `pat-${base}@example.com`, `outside-${base}@example.com`, `agent-${base}@example.com`, `co-${base}@example.com`, 'bad', '', null]);
    const calc = () => pick<unknown>([undefined, { flat: 700 }, { min: 5, max: 4 }, { min: 5, max: 5, extra: { z: 1, 5: 2 } }, { countries: [' us ', 'DE'], exclude: true }, { countries: ['USA'] }, { taxRate: 1.25, subtotalBasis: 'pre_discount' }, { taxRate: -1 }, { taxRate: 100001 }, { flat: -1 }, { flat: 1.5 }, 'x', null, {}]);
    const url = () => pick(['https://hook.example.com/a?b=1#c', 'http://HOOK.example.com:80', 'https://hook.example.com/ä b', 'not a url', '', 'http://127.0.0.1/x', 'https://inside.example.com/', 'https://missing.example.com/', 'ftp://hook.example.com/', 'https://u:p@hook.example.com/']), host = () => pick(['smtp.example.com', 'SMTP.example.com.', '10.0.0.1', 'localhost', 'inside.example.com', 'missing.example.com', 'smtp', 'x.internal', '-bad.example.com', '']);
    const site = () => pick(['https://new.example.com/', 'https://NEW.example.com:443/a/../b//', 'https://user:p@x.example.com', 'http://localhost:3000/', 'http://x.example.com', 'https://x.example.com?q=1', 'https://x.example.com/#', 'https://x.example.com/?', 'ftp://x', 'nope', '', null, 'https://bücher.example/', 'https://[::1]:8443/x/']);
    const names = () => pick([['new.example.com'], ['Shop.Example.com.', 'shop.example.com', 'x.y.io'], ['com'], ['co.uk', '*.x.com', '1.2.3.4', 'a_b.com', 'x', 'y'], ['b.example.org'], ['sub.b.example.org'], ['example.org'], ['taken.example'], [], [''], ['xn--bcher-kva.example']]);
    const flags = { deletes: 0 };
    const some: (() => Send)[] = [
      () => ({ m: 'GET', p: '/v1/admin/settings/store' }), () => ({ m: 'GET', p: '/v1/admin/settings/identity' }), () => ({ m: 'GET', p: '/v1/admin/settings/order-numbering' }), () => ({ m: 'GET', p: pick(['/v1/admin/shipping-methods', '/v1/admin/tax-zones', '/v1/admin/webhooks', '/v1/admin/currency-rates', '/v1/admin/staff/invites']) }), () => ({ m: 'GET', p: '/v1/admin/staff' }),
      () => ({ m: 'PATCH', p: '/v1/admin/settings/store', body: pick([{ name: text() }, { currency: pick(['usd', ' EUR', 'JPY', 'XXX', '']) }, { taxRate: pick([0, 500, 10001, 1.5]), taxInclusive: true }, { name: 'New & <b>', currency: 'GBP', shippingTaxable: chance(0.5) }, {}]) }),
      ...[1, 2].map(() => () => ({ m: 'PATCH', p: '/v1/admin/settings/store', body: { ...pick([{ name: w.label() }, { currency: 'EUR', taxRate: 5 }, {}]), hostnames: names(), ...pick([{}, { storefrontUrl: site() }]) } })),
      () => ({ m: 'PATCH', p: '/v1/admin/settings/store', body: { hostnames: names() } }), () => ({ m: 'PATCH', p: '/v1/admin/settings/store', body: { storefrontUrl: site() } }), () => ({ m: 'PATCH', p: '/v1/admin/settings/store', who: 'agent', body: pick([{ hostnames: ['x.example.com'] }, { storefrontUrl: 'https://x.example.com', hostnames: [], name: 'N' }, { name: 'Agent' }]) }),
      () => ({ m: 'PATCH', p: '/v1/admin/settings/payments', body: pick([{ stripe: true }, { cod: false, manual: false }, { nmi: { enabled: true, mode: 'live' } }, { sezzle: { mode: 'test' }, nmi: false }, { stripe: { mode: 'live' } }, { stripe: { enabled: true } }, { paypal: true }, { nmi: { enabled: 1 } }, { nmi: { x: 1 } }, {}, { constructor: true }]) }),
      () => ({ m: 'PATCH', p: '/v1/admin/settings/payments/stripe-mode', body: { mode: pick(['test', 'live', 'live', 'x']) } }), () => ({ m: 'PATCH', p: '/v1/admin/settings/google', body: { clientId: pick(['abc', '', null, 5]) } }), () => ({ m: 'PATCH', p: '/v1/admin/settings/apple', body: { servicesId: pick(['com.example.web', ' x ', '', null, 'bad id', undefined]) } }),
      () => ({ m: 'PATCH', p: '/v1/admin/settings/notifications', body: pick([{ order: false }, { nested: { b: [1, null], a: 1.0 }, 10: 'x' }, {}, [], 'x']) }),
      () => ({ m: 'PATCH', p: '/v1/admin/settings/order-numbering', body: pick([{ prefix: 'A-' }, { prefix: 'A-', nextNumber: pick([5, 6, 100]), minDigits: 4 }, { suffix: '/x', prefix: '' }, { prefix: 'A1' }, { suffix: '9' }, { prefix: 'ä' }, { nextNumber: pick([1501, 3000, 0]) }, { prefix: '', suffix: '', nextNumber: 1501 }, { minDigits: 13 }, { other: 1 }, {}, { prefix: 'a.b', nextNumber: 78 }]) }),
      () => ({ m: 'PATCH', p: '/v1/admin/settings/identity', body: pick([{ storeName: 'N', colors: { accent: '#1', primary: '#2', extra: 'x' } }, { address: null, logoImageUrl: null }, { address: { streetAddress: 's' } }, { fontFaces: [{ family: 'F', url: '/fonts/a.woff2', style: 'italic' }] }, { fontFaces: [{ family: 'F', url: 'https://x/a.woff2' }] }, { policies: { returns: { sub: 's' } }, social: {} }, { unknown: 1 }, {}]) }),
      () => ({ m: 'PATCH', p: '/v1/admin/settings/publish', body: { published: pick([true, true, false, 'x']) } }), () => ({ m: 'POST', p: '/v1/admin/settings/preview-token' }),
      () => ({ m: 'POST', p: '/v1/admin/shipping-methods', body: { code: pick(['a', ' b ', '', 'x'.repeat(65)]), name: w.label(), calculator: calc(), enabled: pick([undefined, false]) } }), () => ({ m: 'PATCH', p: `/v1/admin/shipping-methods/${id(ids.ship)}`, body: pick([{ calculator: calc() ?? { flat: 1 } }, { code: pick(['code0', 'code1', 'other']) }, { name: w.label(), enabled: false }, { enabled: 'x' }, {}, { unknown: 1 }]) }),
      () => ({ m: 'POST', p: '/v1/admin/tax-zones', body: { name: w.label(), countries: pick([['us', ' de'], ['USA'], [], undefined]), rate: pick([100, 875, 10001]), priority: pick([undefined, undefined, undefined, -3, 1.5, 2147483647, 2147483648, -2147483649]), enabled: pick([undefined, false]) } }), () => ({ m: 'PATCH', p: `/v1/admin/tax-zones/${id(ids.zone)}`, body: pick([{ countries: ['ß1', 'fr'] }, { rate: 5, priority: 2 }, { name: w.label() }, { enabled: false }, { rate: -1 }, { priority: 2147483648 }, {}]) }),
      () => ({ m: 'POST', p: '/v1/admin/webhooks', body: { url: url(), topics: pick([['*'], ['order.paid', 'x'], ['health.canary'], []]) } }), () => ({ m: 'PATCH', p: `/v1/admin/webhooks/${id(ids.hook)}`, body: pick([{ url: url() }, { topics: pick([['a'], [], ['health.canary']]) }, { enabled: false, topics: ['b'] }, {}]) }),
      () => ({ m: 'DELETE', p: pick([`/v1/admin/shipping-methods/${id(ids.ship)}`, `/v1/admin/tax-zones/${id(ids.zone)}`, `/v1/admin/webhooks/${id(ids.hook)}`]) }),
      () => ({ m: 'POST', p: '/v1/admin/staff', body: { email: mail(), role: pick([undefined, 'owner', 'manager', 'read_only', 'x']), password: pick([password, password, 'short']) } }), () => ({ m: 'PATCH', p: `/v1/admin/staff/${id(ids.staff)}`, body: { role: pick(['owner', 'manager', 'staff', 'read_only', 'x']) } }),
      () => (flags.deletes++ < 2 ? { m: 'DELETE', p: `/v1/admin/staff/${id(ids.staff)}` } : { m: 'GET', p: '/v1/admin/staff' }), () => ({ m: 'POST', p: `/v1/admin/staff/${pick([ids.staff[0]!, ids.staff[1]!, ids.staff[2]!, w.id('2', 8), w.id('ff', 1), 'nonsense'])}/revoke-sessions` }),
      () => ({ m: 'PUT', p: `/v1/admin/staff/${id(ids.staff)}/permissions`, body: { permissions: pick<unknown>([{ refunds: true, loyalty: false }, {}, { giftcards: true, webhooks: true, releases: true }, { custom: true }, { refunds: 1 }]) } }),
      () => ({ m: 'POST', p: '/v1/admin/staff/invites', body: { email: mail(), role: pick([undefined, 'owner', 'manager', 'x']) }, net: pick(['ok', 'ok', 'refuse', 'throw']) }),
      () => ({ m: 'POST', p: '/v1/admin/staff/accept', who: pick(['nobody', 'nobody', 'nobody', 'outside', 'outsideForged', 'outsideBearer', 'pat', 'owner', 'agent']), body: { token: `invite-${base}-${pick(invites)[0]}`, password: pick([undefined, password, 'a new password', 'short']), currentPassword: pick([undefined, password, 'wrong password']) } }),
      () => ({ m: 'POST', p: '/v1/admin/staff/accept', who: 'nobody', body: { token: pick([`invite-${base}-sealed`, `invite-${base}-sealed2`, 'unknown', '']), currentPassword: password, totp: pick([undefined, 'ABCD-efgh ijkl-mnop', 'usedusedusedused', '12345', ' ']) } }),
      () => ({ m: 'PUT', p: `/v1/admin/currency-rates/${pick(['eur', 'GBP', 'EURO', 'ßab'])}`, body: { rate: pick([10000, 0, 1.5, 9900, 2147483647, 2147483648]), enabled: pick([undefined, false]) } }),
      () => ({ m: 'GET', p: '/v1/admin/payments/settings' }), () => ({ m: 'PUT', p: `/v1/admin/payments/settings/${pick(['stripe', 'stripe', 'nmi', 'sezzle', 'paypal'])}/${mode()}`, body: { fields: pick<unknown>([{ secretKey: pick(['sk_test_synthetic9999', live]) }, { webhookSecret: 'whsec_typed', publishableKey: 'pk_test_synthetic7777' }, { securityKey: 'nmi-new-key' }, { privateKey: 'priv "ä" 1', publicKey: 'pub' }, { secretKey: '' }, { bogus: 'x' }, {}]) } }),
      ...['stripe/test', 'stripe/live', 'nmi/test', 'nmi/live', 'sezzle/sandbox', 'sezzle/production', 'sezzle/live'].map((x) => () => ({ m: 'POST', p: `/v1/admin/payments/settings/${x}/verify` })),
      () => ({ m: 'POST', p: `/v1/admin/payments/settings/stripe/${pick(['test', 'live', 'x'])}/webhook` }), () => ({ m: 'POST', p: `/v1/admin/payments/settings/stripe/${pick(['test', 'live', 'x'])}/payment-method-domains` }), () => ({ m: 'POST', p: `/v1/admin/payments/settings/stripe/${pick(['test', 'live'])}/payment-method-domains` }),
      () => ({ m: 'GET', p: '/v1/admin/email/settings' }), () => ({ m: 'PUT', p: '/v1/admin/email/settings', body: { preset: pick(['custom', 'custom', 'gmail', 'resend', 'ses', 'x']), host: pick([undefined, host(), host()]), port: pick([undefined, 25, 22, 0]), secure: pick([undefined, true]), user: pick([undefined, 'u2']), from: pick([undefined, 'From@example.com', 'bad']), credential: pick([undefined, '', 'new pass 77']) } }),
      () => ({ m: 'PUT', p: '/v1/admin/email/settings', who: pick(['owner', 'owner', 'both', 'manager']), body: { preset: pick(['custom', 'gmail', 'postmark', 'resend']), host: 'mx.example.com', port: pick([undefined, 465, 2525]), user: 'u3', from: pick([undefined, 'own2@example.com']), credential: pick([undefined, 'relay pass 1']) } }),
      () => ({ m: 'POST', p: '/v1/admin/email/settings/test-send', body: { to: pick(['me@example.com', 'bad']) }, net: pick(['ok', 'refuse']) }),
      () => ({ m: 'GET', p: `/v1/admin/preferences/${pick(['export', 'other', 'Bad', 'a'.repeat(65)])}` }), () => ({ m: 'PUT', p: `/v1/admin/preferences/${pick(['export', 'x.y-z'])}`, body: pick<unknown>([{ value: { z: 1, a: [null, 'ü'], 5: 1.50 } }, { value: null }, {}, { value: 'x'.repeat(66000) }, { value: 0 }]) }),
    ];
    for (let i = 0; i < 170; i++) { const s = pick(some)(); await ask({ ...s, who: s.who ?? who() }); }
    await ask({ m: 'POST', p: '/v1/admin/staff/accept', who: 'nobody', body: { token: `invite-${base}-${pick(['sealed', 'sealed2'])}`, currentPassword: password, totp: `{{totp:${secret}}}` } });
    for (const [m, p] of [['POST', '/v1/admin/shipping-methods'], ['PUT', '/v1/admin/email/settings'], ['PATCH', '/v1/admin/settings/store']] as const) await ask({ m, p, who: 'owner', raw: pick(['{', '', '[]', 'null']), h: pick([{ 'content-type': 'application/json' }, {}]) });
    await ask({ m: 'POST', p: '/v1/admin/shipping-methods', who: 'owner', body: { code: 'plain', name: 'Plain' } });
    await ask({ m: 'PATCH', p: `/v1/admin/shipping-methods/${ids.ship[0]}`, who: 'owner', body: { calculator: { flat: 1, zones: [{ to: 'US' }] } } });
    void nopass;
  }, { place: 2, tables: ['shipping_method', 'tax_zone', 'staff_invite', 'webhook_endpoint'], keyed: ['admin_user', 'store_secret'], dumps: (w) => [
    `SELECT 'secret ' || (to_jsonb(x) - 'iv' - 'ciphertext' - 'auth_tag')::text FROM store_secret x WHERE store_id IN ('${w.a}', '${w.b}')`, `SELECT 'rate ' || to_jsonb(x)::text FROM currency_rate x WHERE store_id IN ('${w.a}', '${w.b}')`, `SELECT 'preference ' || to_jsonb(x)::text FROM admin_preference x WHERE store_id IN ('${w.a}', '${w.b}')`,
    `SELECT 'numbers ' || to_jsonb(x)::text FROM order_number_sequence x WHERE store_id IN ('${w.a}', '${w.b}')`, `SELECT 'member ' || to_jsonb(x)::text FROM admin_user_store x WHERE store_id IN ('${w.a}', '${w.b}')`, `SELECT 'device ' || to_jsonb(x)::text FROM admin_device_token x WHERE store_id IN ('${w.a}', '${w.b}')`, `SELECT 'token ' || to_jsonb(x)::text FROM admin_api_token x WHERE store_id IN ('${w.a}', '${w.b}')`,
    ...['admin_user', 'session', 'admin_recovery_code'].map((t) => `SELECT '${t} ' || (to_jsonb(x) - 'password_hash' - 'last_seen_at')::text${t === 'admin_user' ? " || (x.password_hash IS NOT NULL)::text" : ''} FROM ${t} x WHERE ${t === 'admin_user' ? 'id' : 'admin_user_id'} IN (SELECT id FROM admin_user WHERE email LIKE '%${w.slugA.slice(4, 12)}@example.com')`),
    `SELECT 'steps ' || admin_user_id::text || ' ' || count(*)::text FROM admin_totp_used_step WHERE admin_user_id IN (SELECT id FROM admin_user WHERE email LIKE '%${w.slugA.slice(4, 12)}@example.com') GROUP BY admin_user_id`,
  ] });
  expect(calls).toBeDefined();
}, 1500000);
