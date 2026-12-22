/** GET /v1/shop catalog reads: products, detail, stock, reviews, search, collections, currencies and merchant feeds, answered
 *  by the real app over random shops. */
import { test } from 'vitest';
import { buildHttpApp } from '../src/app.js';
import { chance, enc, generate, insert, int, json, name, pick, shop, uuid, when, WORDS, type Shop } from './catalog-lib.vec.js';

const SLUGS = ['tee', 'pan-1', 'UPPER', 'a_b', 'ünï-ß', 'with space', 'a/b', '100%', 'search', 'x.csv', 'stock', '日本'];
const RULE = () => ({ field: pick(['title', 'vendor', 'productType', 'tag', 'price', 'price', ...(chance(0.05) ? ['nope'] : [])]), op: pick(['equals', 'contains', 'starts_with', 'gt', 'lt', ...(chance(0.1) ? ['regex'] : [])]), value: pick(['blade', ' ACME ', 'a', 'new', 'a%b', '_', '\\', '2500', '100', '1e3', ' 5 ', '', 'knife', ...(chance(0.12) ? ['19.99', '3000000000', 'Infinity', '-0'] : [])]) });
const RULES = () => pick([null, null, null, { match: 'all', conditions: [] }, { match: 'none', conditions: [RULE()] }, [], json('x'), { match: pick(['all', 'any']), conditions: [RULE()] }, { match: pick(['all', 'any']), conditions: [RULE(), RULE()] }, { match: 'any', conditions: [RULE(), RULE(), RULE()] }]);
const FEEDS = () => pick([undefined, undefined, {}, { brand: 'B & "Co"', titleTemplate: '{productName} – {Option:Color} – {option: size } – {variantName}{nope}', variantLinkParams: ['color', ' Size ', 'color', ''], itemGroupId: 'skuBase', customLabels: ['a', 5, null], assetBaseUrl: 'https://img.example/x//' },
  { titleTemplate: '{feedTitle} – {Option:material}', productUrlPattern: '/shop/{slug}?a=1', variantLinkParams: ['material', 'the size'], ageGroup: '', gender: 'male', material: 'steel, "hard"', productType: 'PT' }, { titleTemplate: '{variantName}{variantName} '.repeat(12) + '😀'.repeat(60), productUrlPattern: '/none', customLabels: 'x' }]);
const CONFIG = (slug: string) => ({ hostnames: [`${slug}.example`], ...pick([{}, { pricing: { variantRule: 'sale' } }, { pricing: { variantRule: 'preorder' } }, { pricing: null }]), ...pick([{}, { storefrontUrl: 'https://shop.example///' }]), feeds: FEEDS(),
  ...pick([{}, { reviews: { enabled: false } }, { reviews: { allowGuests: true, requirePurchase: true } }, { reviews: { enabled: false, extra: 1 } }, { reviews: [] }]),
  ...pick([{}, { loyalty: { enabled: true, reviewBonusPoints: 40 } }, { loyalty: { enabled: true, reviewBonusPoints: -1 } }]) });
const NUMBERS = ['0', '1', '2', '3', '24', '100', '101', '-1', '1.5', '', ' 2 ', '0x3', '1e1', 'abc', 'NaN', 'Infinity', '9007199254740993', '%zz', '+3', '2&K=3', '10000', '10001'];

test('catalog', async () => {
  const app = buildHttpApp();
  await generate('catalog', 30, app, async (n, tag, seed, ask) => {
    const extra = (s: Shop) => {
      for (const c of ['EUR', 'gbp', 'JPY']) if (chance(0.7)) s.sql.push(insert('currency_rate', { store_id: s.id, currency: c, rate: pick([9123, 1, 0, 1500000, 12345]), enabled: chance(0.8) }));
      for (let i = 0; i < 6; i++) {
        const id = uuid(), slug = ['all', 'smart', 'a b', 'ünï', 'hidden', 'none'][i]!;
        s.collections.push(slug);
        s.sql.push(insert('collection', { id, store_id: s.id, slug, name: name(), description: chance(0.5) ? name() : null, rules: i === 1 ? { match: pick(['all', 'any']), conditions: [RULE()] } : RULES(), published: i !== 4, seo_title: chance(0.4) ? name() : null, seo_description: null, updated_at: when() }));
        for (const p of s.productIds) if (chance(0.6)) s.sql.push(insert('collection_product', { store_id: s.id, collection_id: id, product_id: p, position: int(0, 3) }));
      }
      return s;
    };
    const a = extra(shop(`${tag}-a`, { slugs: SLUGS, config: CONFIG(`${tag}-a`) }));
    const b = extra(shop(`${tag}-b`, { slugs: SLUGS, config: n % 3 === 0 ? { ...CONFIG(`${tag}-b`), published: false } : CONFIG(`${tag}-b`) }));
    // A reference beyond Unicode, and rules an older admin could store.
    if (n % 9 === 4) a.sql.push(`UPDATE product SET description = 'x &#${pick(['1114112', '55357', '99999999999999999999'])}; &#x1f525;' WHERE id = '${a.productIds[0]}'`);
    if (n % 9 === 5) a.sql.push(`UPDATE collection SET rules = '{"match":"any","conditions":[${pick(['null', '{"field":"title","op":"equals"}', '{"field":"price","op":"gt","value":5}', '{"field":"price","op":"gt"}', '"x"'])}]}' WHERE store_id = '${a.id}' AND slug = 'smart'`);
    await seed([...a.sql, ...b.sql]);
    const C = '/v1/shop/catalog', H = (s: Shop) => chance(0.85) ? { 'x-store-slug': s.slug } : { 'x-forwarded-host': `${s.slug}.example` };
    for (const s of [a, b]) {
      const h = () => H(s);
      await ask(`${C}/products`, h()); await ask(`${C}/products?limit=2&offset=${int(0, 3)}`, h()); await ask(`${C}/products?limit=100&offset=2`, h());
      for (const c of s.collections) { await ask(`${C}/products?collectionSlug=${enc(c)}`, h()); await ask(`/v1/shop/collections/${enc(c)}`, h()); }
      await ask(`/v1/shop/collections/all?page=2&pageSize=2`, h()); await ask(`/v1/shop/collections/all?pageSize=3&page=9007199254740991`, h()); await ask('/v1/shop/collections/missing', h());
      await ask(`${C}/collections`, h()); await ask('/v1/shop/currencies', h());
      for (const p of SLUGS) {
        await ask(`${C}/products/${enc(p)}${pick(['', '', '?currency=eur', '?currency=', '?currency=GBP', '?currency=xxx', '?currency=a&currency=b', '?currency=stra%C3%9Fe'])}`, h());
        await ask(`${C}/products/${enc(p)}/stock`, h());
        await ask(`${C}/products/${enc(p)}/reviews${pick(['', '?limit=3', '?limit=2&offset=2&sort=highest', '?sort=lowest&limit=50', '?sort=newest&offset=3', '?sort=worst&limit=51'])}`, h());
      }
      for (let i = 0; i < 12; i++) await ask(`${C}/search?term=${enc(pick([pick(WORDS) + 'a', 'bl', 'BLADE', 'milk', 'ü', 'ÜN', '__', '%%', 'a\\', '100%', '😀', '日本', '  ', 'x'.repeat(121), '😀😀']))}${pick(['', '&inStock=true', '&inStock=false', '&inStock=1', '&take=1&skip=1', `&collectionSlug=${enc(pick(s.collections))}`, '&take=2'])}`, h());
      for (const f of ['google', 'facebook.csv', 'pinterest', 'Google', 'google.CSV', 'bing', '.csv', 'google.csv.csv']) await ask(`/v1/shop/feeds/${f}`, h());
    }
    const h = H(a);
    for (let i = 0; i < 8; i++) {
      await ask(`${C}/products?limit=${pick(NUMBERS)}&offset=${pick(NUMBERS)}${chance(0.2) ? '&limit=5' : ''}`, h);
      await ask(`/v1/shop/collections/all?page=${pick(NUMBERS)}&pageSize=${pick(NUMBERS)}`, h);
      await ask(`${C}/products/${enc(pick(a.products))}/reviews?limit=${pick(NUMBERS)}&offset=${pick(NUMBERS)}&sort=${pick(['', 'newest', 'x'])}`, h);
    }
    for (const p of ['?collectionSlug=' + 'x'.repeat(201), '?collectionSlug=a&collectionSlug=b', '?limit&offset', '?&&limit=1&=2', '?limit=1#frag', '?l%69mit=1', '?collectionSlug=%E2%82', '?collectionSlug=%C3%BCn%C3%AF%ff', '?collectionSlug=a+b']) await ask(`${C}/products${p}`, h);
    for (const p of ['/search', '/search?term=x', '/search?term=ab&term=cd', '/search?term=ab&inStock=true&inStock=true', '/search?term=%00%00', '/search?take=0&skip=-1&inStock=', '/products/%C3%28', '/products/%E0%A4', '/products/a%2Fb', '/products/a%252Fb', '/products/tee/', '/products//stock', '/products/%00', '/products/tee/nothing', '/products/%74ee', `/products/${'a'.repeat(201)}/reviews`, '/products/-x/reviews', '/products/%C5%BF/reviews?limit=0'])
      await ask(C + p, h);
    await ask(`${C}/products?limit=1`, h, 'HEAD'); await ask(`${C}/products/none`, h, 'HEAD');
    for (const bad of [{ 'x-store-slug': 'nope-' + tag }, { 'x-store-slug': 'Bad Slug' }, { 'x-forwarded-host': `nobody-${tag}.example` }] as Record<string, string>[]) { await ask(`${C}/products`, bad); await ask(`${C}/products?limit=0`, bad); }
    if (n % 10 === 1) for (let i = 0; i < 62; i++) { const r = await ask(`${C}/search?term=zz`, { 'x-store-slug': b.slug, 'x-real-ip': '203.0.113.9' }); if (r.s === 429 && chance(0.7)) break; }
  });
}, 600000);
