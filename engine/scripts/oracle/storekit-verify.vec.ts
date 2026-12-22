/** Differential corpus for the signature checks of internal/storekit: chains, headers, payloads and OCSP answers that are
 *  right, and ones wrong in one place. */
import { it } from 'vitest';
import http from 'node:http';
import { writeFileSync } from 'node:fs';
import { chance, corrupt, int, N, paths, pick, replacements, writer } from './fuzz-lib.js';
import { answer, CHAINS, jws, rootDer, verifiers } from './storekit-lib.vec.js';
import { verifyStoreKitNotificationForDeployment, verifyStoreKitTransactionForDeployment } from '../src/licensing/storekit-verify.js';

const BUNDLE = 'com.example.synthetic', ID = 1234567890;
const tx = (o: object = {}): any => ({ transactionId: '200', originalTransactionId: '100', bundleId: BUNDLE, productId: 'pro.monthly', environment: 'Sandbox', purchaseDate: 1760000000000, originalPurchaseDate: 1760000000000, expiresDate: 3700000000000, quantity: 1, type: 'Auto-Renewable Subscription', appAccountToken: 'aaaaaaaa-0000-4000-8000-000000000001', signedDate: 1900000000000, ...o });
const note = (t: any, o: object = {}, d: object = {}): any => ({ notificationType: 'DID_RENEW', subtype: 'BILLING_RECOVERY', notificationUUID: 'u-1', version: '2.0', signedDate: 1900000000000, data: { appAppleId: ID, bundleId: BUNDLE, bundleVersion: '1', environment: 'Sandbox', signedTransactionInfo: t, status: 1, ...d }, ...o });
const commerce = { descriptors: { description: 'd', displayName: 'n' }, estimatedTax: 1, items: [{ SKU: 's', offer: { period: 'P1M', periodCount: 2, price: 5, reason: 'RETENTION' }, refunds: [{ refundAmount: 1, refundReason: 'OTHER' }] }], taxRate: '1' };

it('writes the corpus', async () => {
  writeFileSync(process.env.FUZZ_OUT! + '.root', rootDer.toString('base64')); const w = writer(), n = N(400);
  const app = (o: object = {}) => ({ appleId: pick([ID, ID, undefined]), sandbox: chance(0.9), products: ['pro.monthly', 'pro.forever'], ...o });
  async function check(kind: 'transaction' | 'notification', text: string, a: any, label: string, online = false) {
    const cfg = { bundleId: BUNDLE, allowedProductIds: a.products, appAppleId: a.appleId, allowSandbox: a.sandbox, onlineChecks: online, _verifiersForTests: verifiers(BUNDLE, a.appleId, online) }; let out: any;
    try { out = kind === 'transaction' ? await verifyStoreKitTransactionForDeployment(text, cfg) : await verifyStoreKitNotificationForDeployment(text, cfg); } catch (e) { out = { kind: 'error' }; }
    w.row(kind + (online ? ' online' : ''), { jws: text, app: a, label }, { out }); return out.kind as string;
  }
  const both = async (make: (payload: any) => string, label: string, a = app({ appleId: ID, sandbox: true })) => { await check('transaction', make(tx()), a, label); await check('notification', make(note(jws(tx()))), a, label); await check('notification', jws(note(make(tx()))), a, label + ' inside'); };
  for (const chain of Object.keys(CHAINS) as Array<keyof typeof CHAINS>) await both((p) => jws(p, { chain }), 'chain ' + chain);
  const leaf = JSON.parse(Buffer.from(jws({}).split('.')[0]!, 'base64url').toString()).x5c as string[];
  for (const [label, header] of Object.entries({ none: { alg: 'none' }, hs: { alg: 'HS256' }, es384: { alg: 'ES384' }, 'no alg': { alg: undefined }, 'alg 5': { alg: 5 }, 'no chain': { x5c: undefined }, 'chain of 2': { x5c: leaf.slice(0, 2) }, 'chain of 4': { x5c: [...leaf, leaf[2]] }, 'chain text': { x5c: 'abc' }, 'broken certificate': { x5c: ['AAAA', leaf[1], leaf[2]] }, reversed: { x5c: [...leaf].reverse() }, 'other root in text': { x5c: [leaf[0], leaf[1], 'AAAA'] }, 'typ JWT': { typ: 'JWT' }, 'null chain': { x5c: null } })) await both((p) => jws(p, { header }), 'header ' + label);
  for (const [label, change] of Object.entries<(s: string) => string>({ 'signature cut': (s) => s.slice(0, -4), 'signature changed': (s) => s.slice(0, -6) + (s.at(-6) === 'A' ? 'B' : 'A') + s.slice(-5), 'no signature': (s) => s.replace(/\.[^.]*$/, '.'), 'two parts': (s) => s.replace(/\.[^.]*$/, ''), 'four parts': (s) => s + '.x', 'payload changed': (s) => { const p = s.split('.'); p[1] = Buffer.from(Buffer.from(p[1]!, 'base64url').toString().replace('monthly', 'forever').replace('u-1', 'u-2')).toString('base64url'); return p.join('.'); }, empty: () => '', 'not a jws': () => 'hello', padded: (s) => s + '=', 'space around': (s) => ' ' + s, 'line break': (s) => s + '\n' })) await both((p) => change(jws(p)), label);
  for (const raw of ['null', '5', '"x"', '[]', '{', '', '{"a":1}']) for (const header of [{}, { typ: 'JWT' }]) { await check('transaction', jws(null, { raw, header }), app({ appleId: ID, sandbox: true }), 'payload ' + raw); await check('notification', jws(null, { raw, header }), app({ appleId: ID, sandbox: true }), 'payload ' + raw); }
  // The app's own limits against every environment, product and bundle.
  for (const environment of ['Sandbox', 'Production', 'Xcode', 'LocalTesting', '', undefined]) for (const appleId of [ID, undefined]) for (const sandbox of [true, false]) for (const sent of [ID, ID + 1, undefined]) {
    const a = app({ appleId, sandbox }); if (sent === ID) await check('transaction', jws(tx({ environment })), a, 'environment');
    await check('notification', jws(note(jws(tx({ environment })), {}, { environment, appAppleId: sent })), a, 'environment'); await check('notification', jws(note(jws(tx({ environment: 'Production' })), {}, { environment, appAppleId: sent })), a, 'environment of the purchase');
  }
  for (const o of [{ revocationDate: 1 }, { revocationDate: 0, revocationReason: 1 }, { productId: 'other' }, { productId: '' }, { bundleId: 'x' }, { transactionId: '' }, { originalTransactionId: undefined }, { expiresDate: 1 }, { nbf: 4000000000 }, { nbf: 1 }, { exp: 1 }, { exp: 4000000000 }, { exp: 'x' }, { signedDate: 1000 }, { signedDate: undefined }, { signedDate: 9e12 }, { purchaseDate: undefined }, { advancedCommerceInfo: commerce, commitmentInfo: { billingPeriodNumber: 12 } }, { commitmentInfo: { billingPeriodNumber: 13 } }, { unknown: { a: null } }]) { await check('transaction', jws(tx(o)), app({ appleId: ID, sandbox: true }), 'purchase'); await check('notification', jws(note(jws(tx(o)))), app({ appleId: ID, sandbox: true }), 'purchase'); }
  for (const [name, part] of Object.entries({ summary: { environment: 'Sandbox', appAppleId: ID, bundleId: BUNDLE, productId: 'p', requestIdentifier: 'r', succeededCount: 1, failedCount: 0 }, externalPurchaseToken: { externalPurchaseId: 'SANDBOX_1', tokenCreationDate: 1, appAppleId: ID, bundleId: BUNDLE }, appData: { appAppleId: ID, bundleId: BUNDLE, environment: 'Sandbox', signedAppTransactionInfo: 'x' } })) for (const o of [{}, { bundleId: 'x' }, { externalPurchaseId: 'x' }, { appAppleId: '5' }, { environment: 'Production' }]) await check('notification', jws({ ...note(undefined), data: undefined, [name]: { ...part, ...o } }), app({ appleId: ID, sandbox: true }), name);
  await check('notification', jws(note(undefined)), app({ appleId: ID, sandbox: true }), 'no purchase'); await check('notification', jws(note('')), app({ appleId: ID, sandbox: true }), 'empty purchase');
  // One field wrong, anywhere.
  for (let i = 0; i < n; i++) {
    const t = tx({ ...(chance(0.3) ? { advancedCommerceInfo: commerce, commitmentInfo: { billingPeriodNumber: 2, commitmentPrice: 5 } } : {}), environment: pick(['Sandbox', 'Production']), offerType: 1, isUpgraded: true, price: 5, currency: 'USD' });
    const p = pick(paths(t)), at = p.reduce((v: any, k) => v?.[k], t); await check('transaction', jws(corrupt(t, p, pick(replacements(at)))), app(), 'corrupt ' + p.join('.'));
    const m = note(jws(t), {}, { environment: t.environment }), k = pick(paths(m)), v = k.reduce((x: any, y) => x?.[y], m); await check('notification', jws(corrupt(m, k, pick(replacements(v)))), app(), 'corrupt ' + k.join('.'));
  }
  // Asking whether the certificates were revoked. Go is given the same answers.
  const answers: Record<string, string> = {}; let fault = '';
  const server = http.createServer((q, s) => { const b: Buffer[] = []; q.on('data', (c) => b.push(c)).on('end', () => {
    const who = q.url!.slice(1); if (who === 'silent') { s.statusCode = 503; return s.end(); }
    const cert = ({ leaf: 'leaf', middle: 'middle', gone: 'leaf-gone' } as any)[who], a = fault === who + ' garbage' ? Buffer.from('no') : answer(Buffer.concat(b), who === 'middle' ? 'root' : 'middle', who === 'gone' || fault === who + ' revoked' ? 'R' : 'V', fault === who + ' other' ? 'leaf-384' : cert, fault === who + ' clerk' ? 'mute-middle' : fault === who + ' stranger' ? 'says-stranger' : undefined);
    answers[who] = a.toString('base64'); s.end(a); }); });
  await new Promise<void>((ok) => server.listen(47999, '127.0.0.1', ok));
  for (fault of ['', 'middle revoked', 'middle garbage', 'leaf revoked', 'leaf other', 'leaf garbage', 'leaf clerk', 'leaf stranger']) for (const chain of ['good', 'revoked', 'silent', 'unmarked leaf', 'other curve'] as const) { for (const k of Object.keys(answers)) delete answers[k];
    await check('transaction', jws(tx({ signedDate: 1000 }), { chain }), { ...app({ appleId: ID, sandbox: true }), answers }, `${fault || 'no fault'}, chain ${chain}`, true); await check('notification', jws(note(jws(tx({ environment: 'Production' }), { chain }), {}, { environment: 'Production' })), { ...app({ appleId: ID, sandbox: true }), answers }, `${fault || 'no fault'}, chain ${chain}`, true); }
  server.close(); w.end();
});
