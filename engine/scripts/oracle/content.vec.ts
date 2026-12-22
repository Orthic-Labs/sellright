/** GET /v1/shop content reads: runtime config, identity, blog, shipping methods, SEO files, JSON-LD, cache version, landing
 *  pages and the publish gate, answered by the real app over random shops. */
import { createHash } from 'node:crypto';
import { test } from 'vitest';
import { buildHttpApp } from '../src/app.js';
import { encryptSecret } from '../src/security/secret-crypto.js';
import { chance, enc, generate, insert, int, json, name, pick, shop, uuid, when } from './catalog-lib.vec.js';

const TOKEN = 'preview token/ü', HASH = createHash('sha256').update(TOKEN).digest('hex');
const some = <T,>(o: Record<string, () => T>, p = 0.5) => Object.fromEntries(Object.entries(o).filter(() => chance(p)).map(([k, f]) => [k, f()]));
const text = () => pick(['Text', '  padded ', '', ' ', 'Ünï "q" <b>&amp;', 5, null, 'x'.repeat(201)]);
const url = () => pick(['https://shop.example', 'https://shop.example/', 'HTTP://Shop.Example:80/path?q#x', 'https://user:pw@shop.example:8443', 'https:\\\\back.example\\x', 'ftp://x.example', 'shop.example', '', 'http://192.168.0.1:3000/', 'http://[::1]:80/', 'https://', 'https://a b.example', ' https://trim.example ', 5]);
const range = () => pick([[1, 3], [0, 0], [3, 1], [1.5, 2], [1], ['1', 2], [0, 366], null]);
const seo = () => some<unknown>({
  siteUrl: url, contactEmail: text, searchPath: () => pick(['/shop', '//x', 'shop', '/a b', '/s?x', '/{x}']), productUrlPattern: () => pick(['/shop/{slug}/', '/{slug}', '/p/', '//{slug}', '/{slug}/{slug}', 5]),
  organization: () => some<unknown>({ name: text, logo: text, image: text, description: text, telephone: () => pick(['+1 555', 'x'.repeat(41)]), sameAs: () => pick([['https://a.example', ' ', 5, ' b '], [], 'x']),
    founder: () => pick([{ name: 'Ann', id: 'https://shop.example/#founder' }, { name: ' Bo ', id: 'x' }, { name: '' }, 'x']), address: () => pick([{ postalCode: ' 1 ', streetAddress: 'S', addressCountry: 'US', other: 1 }, {}, null, { addressLocality: 5 }]) }),
  shipping: () => pick([{ rate: '8.00', country: 'us', handlingDays: range(), transitDays: range() }, { rate: 8.125, country: 'US' }, { rate: 0.005, country: 'DE', transitDays: [3, 7] }, { rate: 1.005, country: 'DE' }, { rate: '8.555', country: 'US' }, { rate: 7, country: 'USA' }, { rate: -1, country: 'US' }, { rate: 1e21, country: 'US' }]),
  returns: () => pick([{ days: 7, country: 'us', fees: 'free' }, { days: 30, country: 'US' }, { days: 0, country: 'US' }, { days: 7.5, country: 'US' }, null]),
  robotsDisallow: () => pick([['checkout', '/x'], [], ['', 5]]), staticPaths: () => pick([['/', '/about/?a=1&b=<2>', "/it's"], []]), indexNow: () => pick([{ key: 'ABCDEF0123' }, { key: 'xyz' }, { key: 5 }]),
  robotsHeader: () => pick([['Hello', '# note'], ['a\nb']]), robotsDirectives: () => ['Content-Signal: search=yes', ' x '], robotsExtra: () => pick(['User-agent: X\r\nDisallow: /\r\n\r\n# Sitemaps', '  block \n\n', '', 'y'.repeat(16385)]), robotsSitemaps: () => ['/sitemap.xml', 'other.xml', '/a b', 'c/d.xml'], robotsFooter: () => '# end \n',
}, 0.6);
const identity = () => some<unknown>({ storeName: text, legalName: text, tagline: text, supportEmail: text, logoText: text, logoImageUrl: text, ogImageUrl: text, locale: text, siteOrigin: text, domain: text,
  social: () => pick([{ instagram: 'i', tiktok: '', youtube: 5, other: 'x' }, 'x', null]), colors: () => ({ primary: '#fff', accent: '', text: 5 }), fonts: () => ({ body: 'B' }), address: () => pick([{}, { streetAddress: 5, addressCountry: '' }, null, 'x', [], { postalCode: true, addressLocality: 'Ö' }]),
  policies: () => pick([{ shipping: { label: 'L' }, returns: null, payment: { sub: 5 } }, 'x']) });
const mode = () => pick([undefined, 'live', 'test', 'x']);
const method = () => pick([true, false, { enabled: true, mode: mode() }, { enabled: true }, { enabled: 'yes' }, undefined]);
const loyalty = () => pick([undefined, { enabled: true }, { enabled: true, signupBonusPoints: 50, signupBonusSince: pick([null, '2026-01-01T00:00:00Z']), maxRedeemPercentOfSubtotal: 50, productMultipliers: [{ productId: uuid(), multiplier: 1.5 }] }, { enabled: true, extra: 1 }, { enabled: false }]);
const calculator = () => pick([{ flat: 500 }, { flat: 0, min: 5000 }, { flat: 799.5, max: 4999, countries: ['US', ' ca '] }, { flat: 10, countries: ['US'], exclude: true }, { flat: 1, countries: [], requireCountry: true }, { flat: 2, min: 100, subtotalBasis: 'discounted_with_tax' }, {}, { flat: -5 }, { flat: '12' }, ...(chance(0.1) ? [{ countries: 'US' }] : [])]);

test('content', async () => {
  const app = buildHttpApp();
  await generate('content', 60, app, async (n, tag, seed, ask) => {
    const slug = `${tag}-a`, closed = n % 4 === 0;
    const config = { hostnames: [`${slug}.example`], ...(closed ? { published: false } : chance(0.3) ? { published: pick([true, null, 0]) } : {}), previewTokenHash: pick([HASH, HASH, HASH + 'zz', HASH.toUpperCase(), 'abc', undefined]),
      seo: chance(0.9) ? { siteUrl: 'https://shop.example', ...seo() } : undefined, storefrontUrl: pick([undefined, 'https://front.example/x', 'bad']), identity: chance(0.8) ? identity() : pick([undefined, null, 'x']),
      stripe: pick([undefined, { mode: mode() }]), payments: pick([undefined, { stripe: method(), nmi: method(), sezzle: method() }, { stripe: true, nmi: { enabled: true, mode: 'live' }, sezzle: true }]), loyalty: loyalty(),
      googleClientId: pick([undefined, ' g.apps ', '', ...(chance(0.1) ? [5] : [])]), auth: pick([undefined, { magicLink: true, appleServicesId: ' com.x ' }, { magicLink: 'yes', appleServicesId: '' }, 'x']),
      checkout: pick([undefined, { phoneRequiredOutside: ['us', ' CA ', 'US', 'USA', 5] }, { phoneRequiredOutside: [] }, { phoneRequiredOutside: 'US' }]), pricing: pick([undefined, { variantRule: 'sale' }]) };
    const s = shop(slug, { slugs: ['tee', 'demo-1', 'a b', 'ünï', 'x&y', "it's"], products: 6, config }), other = shop(`${tag}-b`, { slugs: ['tee', 'a b'], config: {} });
    for (const x of [s, other]) {
      for (let i = 0; i < int(0, 3); i++) x.sql.push(insert('collection', { id: uuid(), store_id: x.id, slug: ['new', 'ünï & co', 'hid'][i], name: name(), published: i < 2, updated_at: when() }));
      for (let i = 0; i < int(0, 6); i++) x.sql.push(insert('blog_post', { id: uuid(), store_id: x.id, title: name(), slug: ['first', 'zweiter ü', 'draft', 'future', 'a/b', 'nodate'][i], excerpt: pick([null, name()]), body: 'b', body_html: pick([null, '<p>x</p>']), author_name: pick([null, 'Ann']), reading_time: pick([null, 3]),
        featured_asset_id: chance(0.4) ? pick(x.sql.filter((l) => l.startsWith('INSERT INTO asset ')).map((l) => /VALUES \('([^']+)'/.exec(l)![1]!)) : null, tags: pick([null, ['a', 'b'], json('plain'), json('["x",1.50]'), json('12'), json(null), { b: 1, a: [true, 1e2], 10: 'ten', 9: 0.1 + 0.2 }, []]),
        is_published: i !== 2 && !chance(0.1), publish_date: i === 3 ? '2090-01-01T00:00:00Z' : i === 5 ? null : pick(['2025-03-01T00:00:00Z', '2025-03-01T00:00:00Z', '2024-01-01T10:20:30.4567Z']), seo_title: pick([null, 't']), seo_description: null, created_at: when(), updated_at: when() }));
      for (let i = 0; i < int(0, 5); i++) x.sql.push(insert('shipping_method', { id: uuid(), store_id: x.id, code: `m${i}`, name: name(), calculator: calculator(), enabled: !chance(0.15) }));
      const secret = (provider: string, m: string, field: string, value: string) => { const e = encryptSecret(value, { purpose: `store:${x.id}:${provider}:${m}:${field}` }); x.sql.push(insert('store_secret', { store_id: x.id, provider, mode: m, field, key_version: e.v, iv: e.iv, ciphertext: e.ct, auth_tag: e.tag, last4: value.slice(-4) })); };
      for (const m of ['test', 'live']) {
        if (chance(0.6)) secret('stripe', m, 'secretKey', pick([`sk_${m}_synthetic`, 'sk_test_synthetic', 'pk_test_wrong']));
        if (chance(0.6)) secret('stripe', m, 'publishableKey', pick([`pk_${m}_synthetic`, 'pk_test_synthetic', 'sk_test_wrong']));
        if (chance(0.6)) secret('nmi', m, 'securityKey', 'nmi-synthetic'); if (chance(0.6)) secret('nmi', m, 'tokenizationKey', `tok-${m}`);
        for (const f of ['publicKey', 'privateKey']) if (chance(0.7)) secret('sezzle', pick([m, m === 'test' ? 'sandbox' : 'production']), f, 'sz-synthetic');
      }
    }
    const word = () => pick(['test', 'Tests', 'TEST', 'sample', 'demos', 'Demo', 'history', 'Histories', 'greatest', 'contest', 'Demolition', 'te\u017ft', '\u0130test', 'sdf\u017fdf', 'xSDFSDFx', 'tést', 'testé', 'e\u0301test', '日本test', 'Knife']);
    for (let i = 0; i < 10; i++) s.sql.push(insert('product', { id: uuid(), store_id: s.id, slug: `w${i}${chance(0.3) ? pick(['-test', '_demo', 'test', '-latest', '-test-2', '2test2']) : ''}`, status: 'active', updated_at: when(),
      name: pick(['', ' ', '1', '_', "'", '(', 'a', '😀']) + word() + pick(['', ' ', '2', '_', "'s", '’s', ')', 's', '-', '\u0301', '😀']) }));
    await seed([...s.sql, ...other.sql]);
    const plain: Record<string, string>[] = [{ 'x-store-slug': slug }, { 'x-forwarded-host': `${slug}.example` }, { 'x-store-slug': `${tag}-b` }];
    const open = { 'x-store-slug': slug, 'x-preview-token': closed ? enc(TOKEN) : '' };
    const all = ['/config', '/stripe-key', '/identity', '/blog', '/shipping-methods', '/cache-version', ...['sitemap.xml', 'sitemap-main.xml', 'sitemap-products.xml', 'sitemap-collections.xml', 'sitemap-blog.xml', 'robots.txt', 'indexnow-key.txt', 'jsonld/organization', 'jsonld/products/tee'].map((f) => '/seo/' + f)];
    for (const h of plain) for (const p of all) await ask('/v1/shop' + p, h);
    const q = closed ? `preview_token=${enc(TOKEN)}` : '';
    for (const p of all) await ask(`/v1/shop${p}?${q}`, { 'x-forwarded-host': `${slug}.example` });
    if (closed) for (const h of [open, { 'x-store-slug': slug, cookie: `a=b; sr_preview_token=${enc(TOKEN)}` }, { 'x-store-slug': slug, cookie: 'sr_preview_token=%zz' }, { 'x-store-slug': slug, cookie: `sr_preview_token=; sr_preview_token=${enc(TOKEN)}` }] as Record<string, string>[]) for (const p of ['/identity', '/blog', '/config']) await ask('/v1/shop' + p, h);
    for (const p of ['demo-1', 'a b', 'ünï', 'x&y', "it's", 'none']) await ask(`/v1/shop/seo/jsonld/products/${enc(p)}?${q}`, plain[0]);
    for (const p of ['first', 'zweiter ü', 'draft', 'future', 'a/b', 'nodate', 'none']) await ask(`/v1/shop/blog/${enc(p)}?${q}`, plain[0]);
    for (const p of ['take=2', 'take=2&skip=1', 'take=0', 'take=101&skip=-1', 'skip=100001', 'skip=x&take=1&take=2', 'take=%20 5']) await ask(`/v1/shop/blog?${p}&${q}`, plain[0]);
    for (const p of ['country=us&subtotal=5000', 'country=CA&subtotal=4999&discountedSubtotalWithTax=100', 'country=DE&subtotal=-1', 'subtotal=1.5', 'subtotal=&country=', 'discountedSubtotalWithTax=-1&subtotal=1e999', 'country=US&country=CA', 'subtotal=9007199254740993', 'discountedSubtotalWithTax=', 'country=%20us&subtotal=100000'])
      await ask(`/v1/shop/shipping-methods?${p}&${q}`, plain[0]);
    for (const page of ['subscriber/confirm', 'subscriber/unsubscribe', 'restock-request/cancel']) for (const t of [uuid(), 'nope', '00000000-0000-0000-0000-000000000000', uuid().toUpperCase(), 'a%2Fb']) await ask(`/v1/shop/${page}/${t}?${q}`, plain[0]);
    await ask('/v1/shop/seo/robots.txt', { 'x-forwarded-host': `${slug}.example` }, 'HEAD');
    for (const p of ['/seo/robots.txt', '/identity', '/config', '/cache-version', '/blog?take=0']) await ask('/v1/shop' + p, { 'x-store-slug': 'nope-' + tag });
  });
}, 600000);
