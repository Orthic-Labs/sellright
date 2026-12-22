/** Differential scenarios for internal/storekit: linking purchases, and Apple's notifications in every order, repeated,
 *  at once, and wrong. Purchases are signed by a synthetic authority. Their dates are fixed: a recorded text cannot be
 *  signed again. */
import { it } from 'vitest';
import { writeFileSync } from 'node:fs';
import { chance, int, pick } from './fuzz-lib.js';
import { jws, rootDer, verifiers } from './storekit-lib.vec.js';
import { recorder, sha, Shop, type Step } from './licensing-lib.vec.js';
import { _setStoreKitVerifierOverrideForTests } from '../src/licensing/storekit-config.js';

const base = Number(process.env.FUZZ_SEED ?? 1) * 1e6 + 8e11, N = Number(process.env.FUZZ_N ?? 30), ID = 1234567890;
const PRODUCTS = { 'pro.monthly': { tier: 'pro', seats: 2 }, 'pro.forever': { tier: 'pro', seats: 0, licenseDurationDays: null }, 'pro.year': { tier: 'plus', seats: 1, licenseDurationDays: 365, updatesDurationDays: 30.5 }, plain: {}, broken: 5, odd: { tier: 5, seats: 1.5, licenseDurationDays: 'x' }, none: null, 'pro.upgrade': { tier: 'both', seats: 2 } };
const GOOD = 3786912000000, LATER = 3789504000000, PAST = 1577836800000;
const TYPES = ['DID_RENEW', 'DID_RENEW', 'DID_RENEW', 'EXPIRED', 'EXPIRED', 'REFUND', 'REFUND', 'REFUND_REVERSED', 'REVOKE', 'GRACE_PERIOD_EXPIRED', 'RENEWAL_EXTENDED', 'RENEWAL_EXTENSION', 'DID_FAIL_TO_RENEW', 'SUBSCRIBED', 'TEST', 'PRICE_INCREASE', 'SOMETHING_NEW'];

it('writes the scenarios', async () => {
  writeFileSync(process.env.FUZZ_OUT! + '.root', rootDer.toString('base64'));
  _setStoreKitVerifierOverrideForTests((bundle) => verifiers(bundle, ID));
  const r = await recorder(); let n = base;
  const world = (name: string, o: object = {}) => {
    const w = new Shop(name, n++, 'acme').staff({}), more = new Shop(name, n++, 'other'); [0, 1].forEach((i) => w.customer(i, `c${i}@example.com`)); more.customer(0, 'x@example.com');
    const bundle = 'com.example.' + w.hex; w.add('storekit_app', { id: w.id('b'), app_key: 'acme', bundle_id: bundle, app_apple_id: ID, allow_sandbox: true, product_map: PRODUCTS, ...o }); more.add('storekit_app', { id: more.id('b'), app_key: 'acme', bundle_id: bundle + '.other', app_apple_id: null, allow_sandbox: true, product_map: PRODUCTS });
    const tx = (p: object = {}) => ({ transactionId: '1000', originalTransactionId: '900', bundleId: bundle, productId: 'pro.monthly', environment: 'Production', purchaseDate: 1760000000123, expiresDate: GOOD, type: 'Auto-Renewable Subscription', signedDate: 1900000000000, ...p });
    let u = 0; const note = (type: string, t: object | null, p: any = {}) => ({ notificationType: type, notificationUUID: `${w.id('c', u++)}`, version: '2.0', signedDate: 1900000000000 + (p.at ?? 0), data: { bundleId: bundle, environment: (t as any)?.environment ?? 'Production', ...(p.noId ? {} : { appAppleId: ID }), ...(t ? { signedTransactionInfo: jws(t) } : {}), ...p.data }, ...p.top });
    const link = (t: object, o: any = {}): Step => ({ method: 'POST', path: '/v1/shop/pro/link-storekit', body: { appKey: 'acme', signedTransactionInfo: jws(t), deviceIdHash: sha('dev' + (o.device ?? 0)), platform: o.platform, deviceLabel: o.label, ...o.more }, headers: o.as === null ? {} : w.signedIn(o.as ?? 0), keep: o.keep });
    const tell = (body: unknown): Step => ({ method: 'POST', path: '/v1/webhooks/apple/storekit', body: { signedPayload: typeof body === 'string' ? body : jws(body) }, headers: { 'x-store-slug': '-' } });
    return { w, more, bundle, tx, note, link, tell };
  };

  // Stories: purchases are linked, renewed, refunded and told about in any order, often more than once.
  for (let k = 0; k < N; k++) {
    const { w, more, tx, note, link, tell } = world('story ' + k), told: Step[] = []; await r.open(w, {}, [more]); if (k % 5 === 4) await r.rules('scripted'); if (k % 5 === 3) await r.rules('no sandbox');
    const when = () => ({ at: pick([0, 0, 1, 2, 3, 4, 5]), noId: chance(0.3) });
    const purchase = () => { const o = pick(['900', '900', '901', '902']), renewal = int(0, 3); return tx({ originalTransactionId: o, transactionId: String(1000 + renewal), productId: o === '900' ? 'pro.monthly' : o === '901' ? pick(['pro.forever', 'pro.year', 'plain', 'odd']) : pick(['pro.monthly', 'broken', 'unknown']), environment: pick(['Production', 'Production', 'Sandbox']), expiresDate: o === '901' ? undefined : pick([GOOD, GOOD, LATER, PAST, GOOD + 0.7]), ...(chance(0.1) ? { purchaseDate: undefined } : {}) }); };
    for (let i = 0, m = int(8, 20); i < m; i++) await pick([
      async () => { await r.send(link(purchase(), { device: int(0, 3), as: pick([0, 0, 0, 1, null]), label: pick([undefined, 'Phone', '']), platform: pick([undefined, 'ios', 'macos']), keep: { ['t' + i]: 'activationToken' } })); },
      async () => { await r.send(link(purchase(), { device: int(0, 1), as: 0, keep: { ['t' + i]: 'activationToken' } })); },
      async () => { const s = tell(note(pick(TYPES), purchase(), { ...when(), top: chance(0.2) ? { subtype: 'VOLUNTARY' } : chance(0.1) ? { signedDate: undefined } : {} })); told.push(s); await r.send(s); },
      async () => { const s = tell(note(pick(TYPES), { ...purchase(), ...(chance(0.3) ? { revocationDate: 1770000000456, revocationReason: 1 } : {}) }, when())); told.push(s); await r.send(s); },
      async () => { if (told.length) await r.send(pick(told)); },
      async () => { await r.send({ method: 'POST', path: '/v1/licenses/refresh', body: { app: 'acme', activationToken: `{{t${int(0, i)}}}` } }); },
      async () => { await r.sql(pick([`UPDATE license SET status = 'revoked' WHERE store_id = '${w.store}' AND license_key LIKE 'SK-%'`, `UPDATE license_activation SET state = 'removed', removed_at = '2026-01-01' WHERE store_id = '${w.store}'`, `UPDATE license_activation SET state = 'revoked', revoked_at = '2026-01-02', generation = generation + 1 WHERE store_id = '${w.store}' AND state = 'active' AND device_id_hash IN ('${sha('dev0')}', '${sha('dev2')}')`, `UPDATE license_activation SET state = 'removed', removed_at = '2026-01-03' WHERE store_id = '${w.store}' AND device_id_hash = '${sha('dev1')}'`, `UPDATE license SET seats = ${int(0, 2)} WHERE store_id = '${w.store}'`, `UPDATE license SET metadata = metadata - 'storekit_refund_revoked_at' WHERE store_id = '${w.store}'`, `UPDATE storekit_purchase SET license_id = NULL WHERE store_id = '${w.store}'`, `UPDATE license SET customer_id = '${w.id('1', 1)}' WHERE store_id = '${w.store}'`])); },
    ])();
    await r.close();
  }

  // A policy that uses every hook, with purchases upgraded from one another.
  for (let k = 0; k < Math.ceil(N / 2); k++) {
    const { w, more, tx, note, link, tell } = world('paired ' + k, { product_map: { ...PRODUCTS, ...(k % 4 === 3 ? { 'pro.upgrade': null } : {}) } }), who = ['11111111-1111-4111-8111-111111111111', undefined]; await r.open(w, {}, [more]); await r.rules('paired');
    const old = (o: any = {}) => tx({ originalTransactionId: pick(['900', '901']), productId: 'pro.forever', expiresDate: undefined, appAccountToken: pick([who[0], who[0], who[1]]), ...o }), up = (o: any = {}) => old({ originalTransactionId: pick(['910', '911']), productId: 'pro.upgrade', ...o });
    for (let i = 0, m = int(8, 18); i < m; i++) await pick([
      async () => { await r.send(link(old(), { device: int(0, 2), more: { hint: pick([undefined, 'a', 'b', 'c', 5, null]) } })); },
      async () => { await r.send(link(up(), { device: int(0, 3), as: pick([0, 0, 0, 1]), more: { pairedTransaction: pick([undefined, null, 'x', jws(old()), jws(old()), jws(old()), jws(old()), jws(up())]), hint: pick([undefined, 'a']) }, keep: { ['t' + i]: 'activationToken' } })); },
      async () => { await r.send(link(up({ originalTransactionId: '910', appAccountToken: who[0] }), { device: int(0, 1), more: { pairedTransaction: jws(old({ originalTransactionId: '900', appAccountToken: who[0] })) }, keep: { ['t' + i]: 'activationToken' } })); },
      async () => { await r.send(tell(note(pick(['DID_RENEW', 'REFUND', 'REFUND', 'REFUND_REVERSED', 'EXPIRED']), pick([old, up])(), { at: int(0, 5) }))); },
      async () => { await r.send({ method: 'POST', path: '/v1/licenses/refresh', body: { app: 'acme', activationToken: `{{t${int(0, i)}}}` } }); },
    ])();
    await r.close();
  }

  // A refund takes the devices of the day; what comes after gives back those and no others, within the seats.
  for (const [name, then] of Object.entries({ restored: 'REFUND_REVERSED', renewed: 'DID_RENEW', expired: 'EXPIRED' })) {
    const { w, more, tx, note, link, tell } = world('devices ' + name); await r.open(w, {}, [more]); const forever = () => tx({ productId: 'pro.forever', expiresDate: undefined }), device = (i: number, set: string) => r.sql(`UPDATE license_activation SET ${set}, last_seen_at = last_seen_at WHERE store_id = '${w.store}' AND device_id_hash = '${sha('dev' + i)}'`);
    for (const i of [0, 1, 2, 3, 4]) await r.send(link(forever(), { device: i }));
    await device(1, "state = 'removed', removed_at = '2026-01-01'"); await device(2, "state = 'revoked', revoked_at = '2026-01-01'");
    await r.send(tell(note('REFUND', forever(), { at: 10 }))); await device(3, "revoked_at = '2026-01-02'"); await r.send(tell(note('REFUND', forever(), { at: 11 }))); await r.send(tell(note('DID_RENEW', forever(), { at: 9 }))); await r.send(tell(note(then, forever(), { at: 10 })));
    await r.sql(`UPDATE license SET seats = 1 WHERE store_id = '${w.store}'`); await r.send(tell(note(then, forever(), { at: 11 }))); await r.send(tell(note('REFUND_REVERSED', forever(), { at: 12 }))); await r.send(tell(note('REFUND', forever(), { at: 13 }))); await r.sql(`UPDATE license SET metadata = metadata - 'storekit_refund_revoked_at' WHERE store_id = '${w.store}'`); await r.send(tell(note(then, forever(), { at: 13 })));
    await r.close();
  }

  // One life of a subscription, and the same events told in the wrong order.
  for (const [name, order] of Object.entries({ 'in order': ['SUBSCRIBED', 'DID_RENEW', 'DID_FAIL_TO_RENEW', 'GRACE_PERIOD_EXPIRED', 'EXPIRED', 'DID_RENEW', 'REFUND', 'REFUND_REVERSED'], 'renewal after refund': ['REFUND', 'DID_RENEW'], 'expiry after renewal': ['DID_RENEW', 'EXPIRED'], 'grace period': ['DID_FAIL_TO_RENEW', 'DID_RENEW'] })) {
    const { w, more, tx, note, link, tell } = world(name); await r.open(w, {}, [more]); await r.send(link(tx(), { keep: { t: 'activationToken' } })); await r.send(link(tx(), { device: 1 })); await r.send(link(tx(), { device: 2 }));
    await r.sql(`UPDATE license_activation SET state = 'revoked', revoked_at = '2026-01-01', generation = generation + 1 WHERE device_id_hash = '${sha('dev1')}'`); await r.send(link(tx(), { device: 2 }));
    for (const [i, type] of order.entries()) { await r.send(tell(note(type, tx({ transactionId: String(1001 + i), expiresDate: type === 'EXPIRED' ? PAST : LATER, ...(type.startsWith('REFUND') ? { revocationDate: 1770000000000 } : {}) })))); await r.send({ method: 'POST', path: '/v1/licenses/refresh', body: { app: 'acme', activationToken: '{{t}}' } }); }
    await r.close();
  }

  // Everything wrong with a request.
  const { w, more, bundle, tx, note, link, tell } = world('wrong'); await r.open(w, {}, [more]);
  const hook = (body: unknown, headers = {}): Step => ({ method: 'POST', path: '/v1/webhooks/apple/storekit', body, headers: { 'x-store-slug': '-', ...headers } });
  for (const b of [undefined, '', '{', 'null', '5', '[]', '{}', { signedPayload: 5 }, { signedPayload: '' }, { signedPayload: 'a.b' }, { signedPayload: 'a.b.c' }, { signedPayload: 'a.bnVsbA.c' }, { signedPayload: 'a.' + Buffer.from('{"data":{"bundleId":5},"bundleId":""}').toString('base64url') + '.c' }]) await r.send(hook(b));
  await r.send(tell(note('TEST', null))); await r.send(tell(note('DID_RENEW', null))); await r.send(tell(note('DID_RENEW', tx({ bundleId: 'com.example.none' }), { data: { bundleId: 'com.example.none' } }))); await r.send(tell(note('DID_RENEW', tx({ productId: 'unknown' })))); await r.send(tell(note('DID_RENEW', tx(), { data: { appAppleId: 5 } })));
  // Apple leaves appAppleId out of sandbox notifications.
  await r.send(tell(note('DID_RENEW', tx({ environment: 'Sandbox' }), { data: { appAppleId: undefined } }))); await r.send(tell({ ...tx() })); await r.send(tell(jws(note('DID_RENEW', tx()), { chain: 'stranger' })));
  const bad = tell(jws(note('REFUND', tx()), { chain: 'stranger' })); for (let i = 0; i < 3; i++) await r.send(bad);
  for (let i = 0; i < 33; i++) await r.send({ ...tell(jws(note('REFUND', tx()), { chain: 'unmarked leaf' })), peer: '10.9.9.9' });
  await r.send(tell(note('DID_RENEW', tx({ originalTransactionId: '77', expiresDate: 1e19 })))); await r.send(tell(note('REFUND', tx({ originalTransactionId: '78' })))); await r.send(tell(note('DID_RENEW', tx({ bundleId: bundle + '.other', environment: 'Sandbox' }), { data: { bundleId: bundle + '.other' } })));
  const L = '/v1/shop/pro/link-storekit', dev = sha('d'), ok = jws(tx()), as = w.signedIn(0);
  for (const b of [undefined, '{', 'null', '[]', {}, { appKey: 5, signedTransactionInfo: 5, deviceIdHash: 5, platform: 5, deviceLabel: 5 }, { appKey: '', signedTransactionInfo: 'x', deviceIdHash: 'x', platform: 'tvos', deviceLabel: 'x'.repeat(201) }, { appKey: 'acme', signedTransactionInfo: ok, deviceIdHash: 'x'.repeat(129) }, { appKey: 'acme', signedTransactionInfo: [], deviceIdHash: [1], deviceLabel: null }, { appKey: 'none', signedTransactionInfo: ok, deviceIdHash: dev }, { appKey: 'acme', signedTransactionInfo: 'x'.repeat(30), deviceIdHash: dev }]) await r.send({ method: 'POST', path: L, body: b, headers: as });
  for (const t of [tx({ bundleId: 'x' }), tx({ productId: 'nope' }), tx({ environment: 'Xcode' }), tx({ revocationDate: 5 }), tx({ expiresDate: '5' }), tx({ originalTransactionId: '' }), tx({ expiresDate: 1e19, originalTransactionId: '79' })]) await r.send(link(t)); await r.send(link(tx(), { as: null })); await r.send({ ...link(tx()), headers: { cookie: `sr_cust=cust-0-${w.hex}` } }); await r.send({ ...link(tx()), headers: { ...as, 'x-store-slug': 'nobody' } }); await r.send({ ...link(tx()), headers: { ...as, 'content-type': 'text/plain' } });
  await r.close();
  const no = world('no environment', { app_apple_id: null, allow_sandbox: false }); await r.open(no.w, {}, [no.more]); await r.send(no.link(no.tx())); await r.send(no.tell(no.note('DID_RENEW', no.tx()))); await r.close();
  for (const id of [undefined, ID, 5]) for (const environment of ['Sandbox', 'Production']) { const b = world(`no sandbox here ${id} ${environment}`); await r.open(b.w, {}, [b.more]); await r.rules('no sandbox'); await r.send(b.link(b.tx({ environment }))); await r.send(b.tell(b.note('REFUND', b.tx({ environment }), { data: { appAppleId: id } }))); await r.rules('none'); await r.send(b.link(b.tx({ environment }))); await r.send(b.tell(b.note('REFUND', b.tx({ environment }), { data: { appAppleId: id } }))); await r.close(); }
  const box = world('sandbox only', { app_apple_id: null }); await r.open(box.w, {}, [box.more]); await r.send(box.link(box.tx())); await r.send(box.link(box.tx({ environment: 'Sandbox' }))); await r.send(box.tell(box.note('DID_RENEW', box.tx({ environment: 'Sandbox' }), { data: { appAppleId: undefined } }))); await r.send(box.tell(box.note('REFUND', box.tx()))); await r.close();
  // A failed change is written down, and the next good one resolves it.
  const f = world('failure and recovery'), told = f.tell(f.note('DID_RENEW', f.tx())); await r.open(f.w, {}, [f.more]); await r.sql(`CREATE FUNCTION synthetic_failure() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'synthetic failure for %', NEW.app_key; END $$; CREATE TRIGGER synthetic BEFORE INSERT ON storekit_purchase FOR EACH ROW EXECUTE FUNCTION synthetic_failure()`);
  await r.send(told); await r.send(told); await r.send(f.link(f.tx())); await r.sql('DROP FUNCTION synthetic_failure() CASCADE'); await r.send(told); await r.send(told); await r.send(f.link(f.tx())); await r.close();

  // At once: one notification many times, one purchase by two people, one seat by many devices.
  for (let k = 0; k < Math.ceil(N / 4); k++) {
    const p = world('at once ' + k); p.w.alike = [...[0, 1, 2, 3, 4].map((i) => sha('dev' + i)), p.w.id('c', 1), p.w.id('c', 2)]; await r.open(p.w, {}, [p.more]); const same = p.tell(p.note('DID_RENEW', p.tx()));
    await r.together(Array.from({ length: 4 }, () => same)); await r.together([0, 1, 2, 3, 4].map((i) => p.link(p.tx(), { device: i })));
    await r.together([p.note('REFUND', p.tx()), p.note('REFUND', p.tx())].map((x) => p.tell(x))); await r.together(Array.from({ length: 3 }, () => p.link(p.tx({ originalTransactionId: '950', productId: 'pro.forever', expiresDate: undefined }), { device: 0 }))); await r.close();
  }
  await r.end();
});
