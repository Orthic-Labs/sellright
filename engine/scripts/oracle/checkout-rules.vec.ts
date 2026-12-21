/** Differential corpus for address rules, the phone policy, marketing references and e-mail normalisation. */
import { it } from 'vitest';
import * as rules from '../src/checkout/address-rules.js';
import { addressErrors, firstAddressError } from '../src/checkout/address-check.js';
import { phoneRequiredOutside, shippingPhoneRequired } from '../src/checkout/phone-policy.js';
import { ATTRIBUTION_KEYS, OrderAttributionIn, normalizeAttribution, orderAttribution } from '../src/orders/attribution.js';
import { OrderTrackingIn, adMatchFor } from '../src/orders/ad-match.js';
import { normalizeEmail } from '../src/auth/email.js';
import { N, chance, int, pick, writer } from './fuzz-lib.js';

const ALPHABET = [...'abcXYZkKsS0129 .-\'’‘#/&,()+x', 'ß', 'é', 'É', 'e\u0301', '\u0301', 'ı', 'İ', 'ſ', '\u212A', 'ﬁ', '中', 'я', '٣', '𝔸', '😀', '\u00a0', '\u3000', '\ufeff', '\u0085', '\u2028', '\t', '\n', '\u007f', '\u0000', '\u200b', 'ª', 'ⅷ', '²'];
const noise = (max = 8) => Array.from({ length: int(0, max) }, () => pick(ALPHABET)).join('');
const junk = () => pick<any>([null, 0, 5, 1.5, 1e21, 1e-7, true, false, [], ['US'], [1, null, 'x'], {}, { a: 1 }, '', ' ', noise()]);
const COUNTRIES = ['US', 'us', ' ca ', 'CA', 'GB', 'AU', 'IN', 'DE', 'FR', 'NL', 'PT', 'BR', 'MX', 'CN', 'JP', 'HK', 'IE', 'AE', 'ZW', 'UG', 'ES', 'ß', 'ﬁ', 'USA', 'U', 'ſt', '\u212Ae', ''];
const CODES = ['10001', '10001-1234', '10001 1234', '100011234', '1000', 'K1A 0B1', 'k1a0b1', 'D1A 0B1', '\u212A1A 0B1', 'SW1A 1AA', 'sw1a1aa', 'GIR 0AA', 'gir0aa', 'gır 0aa', 'M1 1AE', '2000', '400001', '400 001', '012345', '75001', '1012 AB', '1012ab', '1012 aſ', '1000-001', '1000001', 'H91 X2Y3', '-1', 'A', 'AB-', 'ſ1', '1'.repeat(12), '1'.repeat(13), '1'.repeat(21)];
const REGIONS = ['CA', 'California', 'cal ifornia', 'Washington D.C.', 'WashingtonDC', 'Québec', 'Quebec', 'QUE\u0301BEC', 'ON', 'nsw', 'New South Wales', 'Texaß', 'ny', 'N.Y.', 'Ontari0', 'District of Columbia', 'us virgin islands', 'Yukon', 'NT', 'PR'];
const PHONES = ['+1 (555) 123-4567', '555 1234', '12345', '5551234 x12', '5551234ext. 99', '5551234 EXT5', '5551234 x1234567', '+', '1234567890123456', '1.2/3-4(5)6', '555\u00a01234', '555\u30001234', '٣٣٣٣٣٣٣', '555123x', 'x123', '+44 20 7946 0958 ext 1', '123456 x123456'];
const maybe = (xs: string[]) => () => chance(0.7) ? pick(xs) : chance(0.7) ? noise() : junk();
const address = (): any => { const a: any = {}; const put = (k: string, p: number, f: () => any) => { if (chance(p)) a[k] = f(); };
  put('fullName', 0.7, () => pick([() => 'José Müller', () => 'R2D2', () => 'AT&T', () => 'x'.repeat(int(99, 102)), () => '😀'.repeat(51), noise, junk])()); put('line1', 0.8, () => pick([() => '1 Main St #4', () => '#/&', () => 'x'.repeat(201), noise, junk])()); put('line2', 0.4, () => pick([() => 'Flat 2B', noise, junk])());
  put('city', 0.8, () => pick([() => 'Austin', () => '--', () => 'y'.repeat(int(99, 102)), noise, junk])()); put('province', 0.7, maybe(REGIONS)); put('postalCode', 0.8, maybe(CODES)); put('country', 0.95, () => pick(chance(0.9) ? COUNTRIES : [junk()])); put('phone', 0.5, maybe(PHONES)); return a; };
const reference = () => pick([() => 'spring_sale', () => ' x ', () => 'a'.repeat(int(254, 259)), () => '😀'.repeat(int(120, 260)), () => 'a' + '😀'.repeat(int(120, 260)), noise, junk])();
const attribution = (): any => chance(0.06) ? junk() : Object.fromEntries([...ATTRIBUTION_KEYS, ...(chance(0.15) ? ['gclid', 'x"y', '7'] : [])].filter(() => chance(0.5)).sort(() => chance(0.5) ? 1 : -1).map(k => [k, reference()]));
const issues = (r: any) => r.success ? [] : r.error.issues.map((i: any) => ({ code: i.code, path: i.path, message: i.message }));
it('writes the corpus', () => {
  const w = writer(), n = N(20000);
  for (const c of [...rules.NO_POSTCODE_COUNTRIES, ...COUNTRIES, ...rules.REGION_REQUIRED_COUNTRIES, 'NO', 'SE']) w.row('country', c, { out: [rules.postcodeRequired(c), rules.regionRequired(c), rules.postcodeLabel(c), rules.postcodeNoun(c)] });
  for (let i = 0; i < n; i++) {
    const a = address(), requireName = chance(0.5), lenient = chance(0.4); w.row('fields', { a, requireName, lenient }, { out: Object.entries(rules.addressFieldErrors(a, { requireName, lenient })) });
    const shipping = chance(0.1) ? null : address(), billing = chance(0.4) ? null : address(), errors = addressErrors({ shippingAddress: shipping, billingAddress: billing });
    w.row('check', { shipping, billing }, { out: errors ? { errors: JSON.stringify(errors), first: firstAddressError(errors) } : null });
    const country = pick(COUNTRIES), region = maybe(REGIONS)(), code = maybe(CODES)(), phone = maybe(PHONES)(), required = chance(0.5), message = (r: rules.RuleResult) => r.isValid ? '' : r.message;
    w.row('single', { country, region, code, phone, required }, { out: [message(rules.validateRegion(region, country)), message(rules.validatePostcode(code, country)), message(rules.validatePhoneLoose(phone, required)), message(rules.validatePersonName(region, 'N')), message(rules.validateCity(region))] });
    if (i % 2 === 0) { const config: any = pick([null, 5, {}, { checkout: null }, { checkout: { phoneRequiredOutside: pick<any>(['US', [], [5], Array.from({ length: int(1, 4) }, () => pick<any>(['US', ' us ', 'ca', 'USA', '', null, 'ſt', '\u212Ae', 'GB']))]) } }]), to = pick<any>([...COUNTRIES, null, 5]);
      w.row('policy', { config, to }, { out: [phoneRequiredOutside(config), shippingPhoneRequired(config, to)] }); }
    const raw = attribution(); w.row('attribution', raw, { out: normalizeAttribution(raw) }); w.row('attributionIn', { raw, keys: raw && typeof raw === 'object' ? Object.keys(raw) : [] }, { out: issues(OrderAttributionIn.safeParse(raw)) });
    if (i % 3 === 0) { const metadata = pick<any>([null, {}, 'x', { attribution: attribution() }]); w.row('stored', metadata, { out: orderAttribution(metadata) }); }
    const tracking: any = chance(0.08) ? junk() : { ...(chance(0.6) ? { obref: reference() } : {}), ...(chance(0.6) ? { visitorId: pick(['abcd-1234', 'short', 'a'.repeat(64), 'a'.repeat(65), 'bad_id_12', '\u212Aabcdefgh', 5]) } : {}), ...(chance(0.1) ? { extra: 1 } : {}) };
    const ip = pick([null, 'unknown', '1.2.3.4', '2001:DB8::1', '1.2.3.4 ', '']), ua = pick([null, '', ' Mozilla/5.0 ', 'a'.repeat(513), 'é'.repeat(600), 'x\ty', '\tMozilla\n', 'a' + '😀'.repeat(300)]);
    w.row('match', { tracking, ip, ua }, { out: adMatchFor(tracking, ip, ua) }); w.row('trackingIn', { raw: tracking, keys: tracking && typeof tracking === 'object' ? Object.keys(tracking) : [] }, { out: issues(OrderTrackingIn.safeParse(tracking)) });
    const email = pick([() => ' Adam@Example.COM\n', () => 'İ@x.com', () => 'ΟΔΟΣ@x.GR', noise])(); w.row('email', email, { out: normalizeEmail(email) });
  }
  w.end();
}, 600000);
