/** Differential corpus for legal manifests and checkout acceptance receipts, one field changed at a time. */
import { it } from 'vitest';
import { legalReceiptForOrder } from '../src/legal/acceptance.js';
import { legalManifestForApp } from '../src/legal/manifests.js';
import { N, chance, corrupt, hex, int, paths, pick, replacements, run, writer } from './fuzz-lib.js';

const URLS = ['https://x.example.com/a', 'HTTPS://X.example.com', ' https://x.com ', 'https:/x.com', 'https:x.com', 'https://', 'https:///x.com', 'http://x.com', 'https://x.com:443', 'https://x.com:99999', 'https://x.com:', 'https://x.com:8x', 'https://u:p@x.com/', 'https://a b.com', 'https://a%20b.com', 'https://a%41.com', 'https://1.2.3.4', 'https://1.2.3.256', 'https://1.2.3', 'https://0x7f.1', 'https://1.2.3.4.5', 'https://a.1', 'https://[::1]/', 'https://[::1', 'https://[::1]:80', 'https://[zz]', 'https://x.com?q', 'https://x.com#h', 'https:\\\\x.com', 'ht\ntps://x.com', 'https://x_y.com', 'https://a..b', 'https://.', 'https://münchen.de', 'https://x.com\\y', 'https://a<b', 'https://%', 'https://08.1', 'https://1.', '//x.com', 'x.com', ''];
const PATHS = ['A.md', '../A.md', 'a/../b', 'a..b', '/A.md', '\\A.md', 'c:/x', 'C:\\x', 'c:x', 'a\u0000b', 'x/..', '..'];
const ROLES: Array<[string, string, boolean]> = [['license', 'agree', true], ['eula', 'agree', true], ['acceptable_use', 'agree', true], ['product_schedule', 'agree', true], ['privacy_notice', 'acknowledge', false], ['third_party_notices', 'notice', false]];
const manifest = (appKey: string): any => { const oss = chance(0.15); return { schema: 2, suite: 'right-suite-desktop', appKey, productName: 'App', licensor: 'Co', effectiveDate: '2026-08-01', acceptanceVersion: pick([`${appKey}-v1`, ' padded ']), ...(oss ? { profile: 'oss' } : chance(0.2) ? { profile: 'proprietary' } : {}),
  documents: (oss ? ROLES.slice(int(0, 4)) : ROLES).map(([role, treatment, material]) => ({ id: `${appKey}-${role}`, role, title: role, version: '1.0', sha256: chance(0.3) ? hex().toUpperCase() : hex(), path: role + '.md', publicUrl: `https://x.example.com/${role}`, treatment, material })),
  ...(chance(0.3) ? { appendices: [{ id: 'ap', title: 'T', sha256: hex(), path: 'ap.md' }] } : {}) }; };
it('writes the corpus', () => {
  const w = writer(), n = N(20000);
  for (let i = 0; i < n; i++) {
    const appKey = pick(['testapp', 'my-app2']), base = manifest(appKey); let config: any = { legalManifests: { [appKey]: base } };
    if (chance(0.8)) { const p = pick(paths(config)), key = p[p.length - 1], value = p.reduce((v: any, k) => v[k], config); config = corrupt(config, p, key === 'publicUrl' ? pick(URLS) : key === 'path' ? pick(PATHS) : pick(replacements(value))); }
    if (chance(0.03)) config = pick<any>([null, 5, {}, { legalManifests: [] }, { legalManifests: null }, { legalManifests: { [appKey]: null } }]);
    const asked = chance(0.98) ? appKey : 'testapp', got: any = run(() => legalManifestForApp(config, asked));
    w.row('manifest', { config, appKey: asked }, 'out' in got ? { out: got.out && { suite: got.out.suite, appKey: got.out.appKey, acceptanceVersion: got.out.acceptanceVersion, roles: got.out.documents.map((d: any) => d.role) } } : got);
    const m: any = base, at = new Date(Date.UTC(2026, int(0, 11), int(1, 28), 1, 2, 3, int(0, 999)));
    let claim: any = { acceptanceVersion: m.acceptanceVersion, eligibilityBasis: pick(['individual', 'enterprise']), authorityConfirmed: true, agreementStatement: pick(['I agree to it.', ' I AGREE ', 'I disagree', 'agreed', 'é agree', 'agreeé']),
      documents: m.documents.filter((d: any) => d.role !== 'third_party_notices').map((d: any) => ({ role: d.role, id: d.id, version: d.version, sha256: chance(0.2) ? d.sha256.toUpperCase() : d.sha256, url: d.publicUrl })) };
    if (chance(0.7)) { const p = pick(paths(claim)), value = p.reduce((v: any, k) => v[k], claim); claim = corrupt(claim, p, pick([...replacements(value), 'x'.repeat(2049)])); }
    if (chance(0.02)) claim = pick<any>([null, 'x', [], 0, {}]);
    const target = chance(0.04) ? { ...m, appKey: pick(['Bad', 'x']) } : m; w.row('receipt', { manifest: target, claim, at: at.toISOString() }, run(() => legalReceiptForOrder(target, claim, at)));
  }
  w.end();
}, 600000);
