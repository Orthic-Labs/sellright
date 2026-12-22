/** Differential corpus for the pure parts of internal/licensing: signed bytes, lifecycle plans, link signatures and small
 *  parsers, on random input with a synthetic key and a fixed clock. */
import { it } from 'vitest';
import { chance, int, pick, uuid, writer, N } from './fuzz-lib.js';
import * as sign from '../src/licensing/sign.js';
import { canonicalLeaseEnvelope } from '../src/licensing/device-leases.js';
import { planLicenseLifecycle } from '../src/licensing/license-lifecycle.js';
import { computeSig, verifyWithSecret } from '../src/licensing/download-url.js';
import { bearerToken, hashActivationToken } from '../src/licensing/tokens.js';
import { isAllowedRedirectHost } from '../src/lib/redirect-allowlist.js';
import { storeKitLicenseKey } from '../src/licensing/storekit-license.js';
import { buildEntitlements, canAccessDownload, canDownloadRelease, canReceiveTieredUpdate, canReceiveUpdate, registerTierCatalog } from '../src/licensing/entitlements.js';

sign.registerSignedFormat({ v: 3, fieldOrder: [...sign.V2_FIELD_ORDER, 'org', 'exp_hint'], extraClaims: (e) => ({ org: 'x' + e.app, exp: 1, tier: 'weak', exp_hint: null }) });
sign.registerSignedFormat({ v: 7, fieldOrder: ['nonce', ...sign.V2_FIELD_ORDER], extraClaims: () => ({ nonce: [1, { b: '<&>' }] }) });
registerTierCatalog('acme', { aliases: { family: 'pro', old: 'basic' }, features: { pro: ['export', 'sync <b>'], basic: [] } });
const word = () => pick(['acme', 'a"b\\c', 'é ', '<app>&', '', 'x'.repeat(int(1, 40)), '日本🎉']);
const maybe = <T,>(f: () => T, p = 0.5): T | undefined => chance(p) ? f() : undefined;
const now = () => int(1_600_000_000_000, 1_900_000_000_000);
const secs = () => pick([int(1_600_000_000, 1_900_000_000), 0, 253402300799]);
const stored = () => pick([null, {}, [], 'x', { kind: 'trial' }, { kind: 'x' }, { tier: 'pro' }, { tier: 'family' }, { tier: 'gold', features: ['a', 1.0, { 10: 1, 2: 1e21, a: null }] }, { tier: 'old' }, { tier: 'pro', features: 'no' }, { features: [] }, { tier: '' }, { tier: null }]);

it('writes the corpus', () => {
  const w = writer(), n = N(4000);
  for (let i = 0; i < n; i++) {
    const at = now(), e: any = { licenseId: uuid(), app: word(), tier: word(), features: Array.from({ length: int(0, 3) }, word), deviceId: word(), ttlSeconds: maybe(() => int(0, 9e6)), expiresAtUnix: pick([undefined, null, secs()]),
      tokenExpiresAtUnix: maybe(secs, 0.3), licenseKind: maybe(() => pick(['trial', 'lifetime', 'term'] as const)), entitlementStage: maybe(() => pick(['time_bound', 'provisional', 'final'] as const)), licenseIssuedAtUnix: maybe(secs),
      confirmationDueAtUnix: pick([undefined, null, secs()]), entitlementScope: maybe(() => pick(['mobile', 'full'] as const), 0.3), offeredVersions: maybe(() => pick([[2], [3], [2, 7, 9], [9], []])) };
    w.row('token', { e, at }, { out: sign.signEntitlement(e, at) });
    const core: any = { leaseId: uuid(), deviceIdHash: word(), pool: pick(['computer', 'mobile', null, word()]), issuedAt: new Date(at).toISOString(), expiresAt: new Date(at + 1e6).toISOString(), graceSeconds: int(0, 9e6), generation: int(0, 5), ...(chance(0.3) ? { entitlementScope: 'mobile' } : {}) };
    w.row('lease', core, { out: sign.signLeaseEnvelope(canonicalLeaseEnvelope(core)) });
    const lic = { createdAt: at - int(0, 60) * 86_400_000 + int(0, 999), expiresAt: pick([null, at + int(-5, 60) * 86_400_000 + int(0, 999)]), metadata: stored() };
    const win = pick([{}, {}, { lifetimeConfirmationDays: int(0, 60) }, { rollingTermTokenDays: int(0, 60), finalLifetimeExpUnix: 5 }]);
    const plan = planLicenseLifecycle({ createdAt: new Date(lic.createdAt), expiresAt: lic.expiresAt == null ? null : new Date(lic.expiresAt), metadata: lic.metadata }, new Date(at), win);
    w.row('plan', { ...lic, at, win }, { out: plan });
    const store = uuid(), art = word(), rel = pick([undefined, uuid()]), exp = pick([Math.floor(at / 1000) + int(-3, 3), at / 1000, 1e21, 0.5, -1]), sec = pick(['s', 'long secret é']);
    const good = computeSig(sec, store, art, exp, rel), sent = pick([good, good, good + 'x', good.slice(1), '']);
    w.row('link', { store, art, rel: rel ?? '', exp, sec, sent, at }, { out: [good, verifyWithSecret(sec, store, art, exp, sent, at, rel)] });
    const l = { status: pick(['active', 'active', 'revoked', 'expired']), updatesUntil: pick([null, at + int(-2, 2)]), expiresAt: pick([null, at + int(-2, 2)]), appKey: pick(['acme', 'other']), metadata: stored() as any };
    const d = { ...l, updatesUntil: l.updatesUntil == null ? null : new Date(l.updatesUntil), expiresAt: l.expiresAt == null ? null : new Date(l.expiresAt) }, pub = at + int(-3, 3);
    w.row('rights', { ...l, pub, at }, { out: [canReceiveUpdate(d, new Date(at)), canAccessDownload(d, new Date(at)), canDownloadRelease(d, new Date(pub)), canReceiveTieredUpdate(d, 'pro', new Date(at)), buildEntitlements(d)] });
    const h = pick(['Bearer ', 'bearer\t', 'BEARER   ', 'Bearer', 'Basic ', ' Bearer ', '']) + pick(['abc', ' abc ', 'a b', 'a\nb', '', ' ', 'x'.repeat(5) + '  ', ' ']);
    w.row('bearer', h, { out: bearerToken(h) });
    const v = pick(['2,3', ' 3 , 2', '2;3', '', 'a,7', '0000003', '000003', '-3', '3.0', ',,', '9,7,2']), offered = sign.parseOfferedVersions(v);
    w.row('offer', v, { out: [offered ?? null, sign.negotiateSignedVersion(offered)] });
    const url = pick(['https://', 'http://', 'HTTPS://']) + pick(['cdn.example.com', 'CDN.Example.com', 'a.cdn.example.com', 'evilcdn.example.com', 'cdn.example.com.evil.com', 'cdn.example.com@evil.com', 'evil.com\\@cdn.example.com', 'evil.com#@cdn.example.com', 'evil.com?cdn.example.com', '', ':80', 'files.example.net:8443', 'cdn.example.com.', '[::1]', 'x y']) + pick(['', '/a.zip', '/a b?c#d']);
    const list = pick(['cdn.example.com, Files.Example.net', '', ',', 'example.com', 'com']);
    w.row('redirect', { url, list }, { out: isAllowedRedirectHost(url, list) });
    const src = { environment: pick(['Sandbox', 'Production']), originalTransactionId: String(int(1, 1e9)), bundleId: 'b' }, app = word();
    w.row('storekit key', { app, ...src }, { out: storeKitLicenseKey(app, src) });
    const tok = word(); w.row('hash', tok, { out: hashActivationToken(tok) });
  }
  w.row('fingerprint', null, { out: sign.signingPublicKeyFingerprint() });
  w.end();
});
