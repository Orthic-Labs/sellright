/** Differential corpora for sealed secrets, outbound URL checks and the database lookups. Needs a disposable *_test
 *  database in DATABASE_URL (runtime role) and OWNER_URL (owner). Synthetic keys only.
 *  The checked-in testdata was made with FUZZ_SEED=20261221 FUZZ_N=60. A go-sealed.jsonl in FUZZ_OUT, written by the Go
 *  test with ENGINE_SEAL_OUT, is opened here too. */
import { afterAll, it, vi } from 'vitest';
import { existsSync, readFileSync, writeFileSync } from 'node:fs';
import { createCipheriv, randomBytes } from 'node:crypto';
import { Pool } from 'pg';
import { rng } from './gateway-lib.js';

const MASTER = Buffer.alloc(32, 0x5a).toString('hex');
vi.hoisted(() => { process.env.NODE_ENV = 'test'; process.env.OUTBOUND_SELF_IPS = '198.41.0.4,2606:4700::1111'; });
process.env.SELLRIGHT_MASTER_KEY = MASTER;
vi.mock('node:os', async (o) => ({ ...await o<object>(), networkInterfaces: () => ({ eth0: [{ address: '93.184.216.34' }, { address: 'fe80::1%eth0' }] }) }));
import { encryptSecret, decryptSecret, deriveKey, last4, rotateSecret } from '../src/security/secret-crypto.js';
import { assertSafeOutboundUrl, isPrivateOrSpecialAddress } from '../src/security/outbound-url.js';
import { GatewayNotConfiguredError, resolveGatewayAccount, resolveConfiguredGatewayAccount } from '../src/payments/gateway-account.js';
import { resolveStripeCreds } from '../src/payments/stripe.js';
import { resolveStoreForGatewayEvent } from '../src/payments/tenant-resolution.js';
import { recordProviderObservation } from '../src/payments/provider-observation.js';
import { withStore } from '../src/db/client.js';

const { int, pick, chance } = rng(Number(process.env.FUZZ_SEED ?? 1));
const N = Number(process.env.FUZZ_N ?? 300), OUT = process.env.FUZZ_OUT!;
const save = (f: string, rows: object[]) => { writeFileSync(`${OUT}/${f}.jsonl`, rows.map((r) => JSON.stringify(r)).join('\n') + '\n'); console.log(f, rows.length); };
const attempt = async (f: () => unknown) => { try { return { out: (await f()) ?? null }; } catch (e) { return { error: (e as Error).message, notConfigured: e instanceof GatewayNotConfiguredError }; } };

it('secrets', async () => {
  const rows: object[] = []; const long = 'Zm9v'.repeat(12);
  const masters = [MASTER, MASTER.toUpperCase(), Buffer.alloc(32, 0xfb).toString('base64'), Buffer.alloc(32, 0xfb).toString('base64url'), Buffer.alloc(33, 0xff).toString('base64'), ` ${MASTER}\n`, '', '  ', 'short', MASTER.slice(1), MASTER + 'zz', long, long.slice(0, 20) + '\n' + long.slice(20), long.slice(0, 20) + '=' + long.slice(20), long.slice(0, 21) + '*' + long.slice(21), long + 'A', MASTER.slice(0, 62), 'é' + long, Buffer.alloc(40, 7).toString('base64')];
  for (const master of masters) { process.env.SELLRIGHT_MASTER_KEY = master;
    rows.push({ kind: 'key', in: { master }, ...await attempt(() => encryptSecret('probe', { purpose: 'p' })) }); }
  process.env.SELLRIGHT_MASTER_KEY = MASTER;
  for (let i = 0; i < N; i++) {
    const purpose = pick(['store:s1:stripe:test:secretKey', 'store:s2:nmi:live:securityKey', 'é', '']), plain = pick(['sk_test_synthetic', 'x', 'pässwörd 😀', '\u0000\n', 'y'.repeat(int(1, 400))]), keyVersion = pick([1, 1, 1, 2, 7]);
    const e = encryptSecret(plain, { purpose, keyVersion });
    const bad = pick([e, e, e, { ...e, v: e.v + 1 }, { ...e, iv: e.ct.slice(0, 16).padEnd(16, 'A') }, { ...e, ct: e.ct.slice(0, -4) }, { ...e, ct: '' }, { ...e, tag: e.iv }, { ...e, tag: '' }, { ...e, tag: e.tag.replace(/=+$/, '') }, { ...e, tag: e.tag.replace(/\+/g, '-').replace(/\//g, '_') }, { ...e, iv: '' }]);
    const p = chance(0.9) ? purpose : 'other';
    const r = await attempt(() => decryptSecret(bad, p));
    rows.push({ kind: 'open', in: { env: bad, purpose: p }, out: 'out' in r ? r.out : null, ok: 'out' in r });
    rows.push({ kind: 'last4', in: { env: e, purpose }, out: last4(plain) });
    if (i % 10 === 0) { const rot = rotateSecret(e, purpose); rows.push({ kind: 'rotate', in: { env: e, purpose }, out: plain, same: JSON.stringify(rot) === JSON.stringify(e) }); }
  }
  save('secrets', rows);
  // Evidence for the short-tag finding: a 4-byte tag, built with the real derived key, is accepted by decryptSecret.
  const key = deriveKey(Buffer.from(MASTER, 'hex'), 'p'), iv = randomBytes(12), c = createCipheriv('aes-256-gcm', key, iv); c.setAAD(Buffer.from('p'));
  const ct = Buffer.concat([c.update('truncated'), c.final()]);
  console.log('SHORT-TAG', await attempt(() => decryptSecret({ v: 1, iv: iv.toString('base64'), ct: ct.toString('base64'), tag: c.getAuthTag().subarray(0, 4).toString('base64') }, 'p')));
  const sealed = `${OUT}/go-sealed.jsonl`;
  if (existsSync(sealed)) { let n = 0; for (const l of readFileSync(sealed, 'utf8').trim().split('\n')) { const r = JSON.parse(l); if (decryptSecret(r.env, r.purpose) !== r.plain) throw new Error('Go envelope does not open'); n++; } console.log(`GO-SEALED opened ${n}`); }
});

it('outbound urls', async () => {
  const rows: object[] = []; const DNS: Record<string, string[]> = { 'good.example': ['8.8.8.8', '2001:4860:4860::8888'], 'mixed.example': ['8.8.8.8', '10.0.0.1'], 'meta.example': ['169.254.169.254'], 'self.example': ['8.8.8.8', '93.184.216.34'], 'self6.example': ['2606:4700:0:0:0:0:0:1111'], 'mapped.example': ['::ffff:127.0.0.1'], 'none.example': [], 'xn--nxasmq6b.example': ['8.8.4.4'] };
  const lookup = async (h: string) => (DNS[h] ?? []).map((address) => ({ address, family: address.includes(':') ? 6 : 4 }));
  const hosts = [...Object.keys(DNS), 'GOOD.example', 'good.example.', 'good.example..', 'localhost', 'LOCALHOST.', 'a.localhost', 'printer.local', 'x.local.', 'localhost.localdomain', 'ip6-loopback', '127.0.0.1', '127.1', '0x7f.1', '0x7f000001', '2130706433', '017700000001', '0177.0.0.1', '8.8.8.8', '8.8.2056', '134744072', '0x8080808', '010.8.8.8', '8.8.8.8.', '256.1.1.1', '1.2.3.4.5', '08.1.1.1', '1.1.1.08', '0x', '1..2', '4294967296', '1e3', '%31%32%37.0.0.1', '%6cocalhost', 'good%2eexample', 'a%00b', 'a b', 'a_b.example', 'a<b', 'a|b',
    '10.1.2.3', '100.64.0.1', '100.128.0.1', '172.15.0.1', '172.16.0.1', '172.31.9.9', '172.32.0.1', '192.168.1.1', '192.0.1.1', '192.1.0.1', '198.17.0.1', '198.18.0.1', '198.19.255.1', '198.20.0.1', '198.51.100.1', '203.0.113.9', '223.255.255.255', '224.0.0.1', '255.255.255.255', '0.0.0.0', '93.184.216.34', '198.41.0.4',
    '[::1]', '[::]', '[::ffff:7f00:1]', '[::ffff:127.0.0.1]', '[::FFFF:8.8.8.8]', '[::ffff:93.184.216.34]', '[2606:4700::1111]', '[2606:4700:0:0:0:0:0:1112]', '[2001:4860:4860::8888]', '[1:0:0:2:0:0:0:3]', '[1:0:2:0:3:0:4:0]', '[::8.8.8.8]', '[fc00::1]', '[fd12::1]', '[fe80::1]', '[fe80::1%25eth0]', '[febf::1]', '[ff02::1]', '[2001:db8::1]', '[2001:0:1::1]', '[2002:7f00:1::]', '[64:ff9b::7f00:1]', '[64:ff9b:1::1]', '[100::1]', '[100:0:0:1::1]', '[::1', '::1]', '[1:2]', '[1::2::3]', '[g::1]', ''];
  const url = () => pick(['https://', 'https://', 'https://', 'http://', 'HTTPS://', 'ftp://', 'file://', 'javascript:', '//', '', 'https:', 'https:/', 'https:///', 'https:\\\\', ' https://', 'ht\ntps://', 'https ://', '1http://']) + pick(['', '', '', '', '', 'u@', 'u:p@', ':@', '@', ':p@', 'a@b@']) + pick(hosts) + pick(['', '', '', ':443', ':80', ':8443', ':0', ':65535', ':65536', ':', ':0080', ':8a', ':+1', ':-1']) +
    pick(['', '', '/', '/hook', '/a/../b', '/a/./b/', '/a/..', '/a/.', '/%2e%2E/x', '/..//x', '\\x\\..\\y', '/a b"<>`{}|^\'', '/é😀', '/%zz%41', '?q=1', '/p?a=b c\'"<>é#f', '?', '#frag', '/x#', '/a\tb', '/;p=1,2:@!$&()*+=~[]']) + pick(['', '', '', ' ', '\n']);
  for (let i = 0; i < N * 12; i++) { const u = i < hosts.length ? `https://${hosts[i]}/x` : url(); rows.push({ kind: 'url', in: { url: u }, ...await attempt(() => assertSafeOutboundUrl(u, { lookup })) }); }
  for (const u of ['', '  ', 'https://good.example/' + 'x'.repeat(2027), 'https://good.example/' + 'x'.repeat(2028)]) rows.push({ kind: 'url', in: { url: u }, ...await attempt(() => assertSafeOutboundUrl(u, { lookup })) });
  for (const h of [...hosts, 'fe80::1%eth0', '::ffff:10.0.0.1', '1:2:3:4:5:6:7:8', '1:2:3:4:5:6:1.2.3.4', '01.2.3.4', '1:2:3:4:5:6:7::', '::0001']) rows.push({ kind: 'address', in: { address: h }, out: isPrivateOrSpecialAddress(h) });
  rows.push({ kind: 'dns', in: DNS }); save('outbound', rows);
});

const owner = new Pool({ connectionString: process.env.OWNER_URL });
afterAll(() => owner.end());
it('database lookups', async () => {
  const rows: object[] = []; const A = 'aaaaaaaa-0000-4000-8000-0000000000a1', B = 'bbbbbbbb-0000-4000-8000-0000000000b2', OA = 'aaaaaaaa-0000-4000-8000-0000000000a3', OB = 'bbbbbbbb-0000-4000-8000-0000000000b4';
  const seed = async (sql: string, ...args: unknown[]) => { await owner.query(sql, args); rows.push({ kind: 'seed', in: { sql, args } }); };
  for (const [id, o, slug] of [[A, OA, 'gw-oracle-a'], [B, OB, 'gw-oracle-b']]) { await seed("INSERT INTO store(id,slug,name,currency) VALUES($1,$2,$2,'USD')", id, slug); await seed('INSERT INTO "order"(id,store_id,code) VALUES($1,$2,$3)', o, id, slug); }
  const secret = async (store: string, provider: string, mode: string, field: string, plain: string, as = `store:${store}:${provider}:${mode}:${field}`) => { const e = encryptSecret(plain, { purpose: as }); await seed('INSERT INTO store_secret(store_id,provider,mode,field,key_version,iv,ciphertext,auth_tag) VALUES($1,$2,$3,$4,$5::int,$6,$7,$8)', store, provider, mode, field, String(e.v), e.iv, e.ct, e.tag); };
  for (const f of ['securityKey', 'tokenizationKey', 'privateKey']) await secret(A, 'nmi', 'test', f, `synthetic-${f}`);
  await secret(A, 'nmi', 'live', 'tokenizationKey', 'only-token'); await secret(A, 'sezzle', 'sandbox', 'publicKey', 'sz-pub'); await secret(A, 'sezzle', 'test', 'publicKey', 'sz-pub-old'); await secret(A, 'sezzle', 'test', 'privateKey', 'sz-priv-old'); await secret(A, 'sezzle', 'production', 'publicKey', 'sz-pub-live');
  for (const f of ['secretKey', 'webhookSecret', 'publishableKey']) await secret(A, 'stripe', 'test', f, `synthetic_test_${f}`);
  await secret(A, 'stripe', 'live', 'secretKey', 'synthetic_live');
  await secret(B, 'nmi', 'test', 'securityKey', 'copied', `store:${A}:nmi:test:securityKey`); await secret(B, 'nmi', 'live', 'securityKey', 'b-live'); await secret(B, 'stripe', 'test', 'webhookSecret', 'moved', `store:${B}:stripe:live:webhookSecret`);
  const pay = (s: string, o: string, method: string, ref: string, acct: string | null, mode: string | null) => seed('INSERT INTO payment(store_id,order_id,amount,method,provider_ref,gateway_account,gateway_mode) VALUES($1,$2,500,$3,$4,$5,$6)', s, o, method, ref, acct, mode);
  const att = (s: string, o: string, method: string, op: string, ref: string, acct: string, mode: string, observed: string | null = null) => seed("INSERT INTO payment_attempt(store_id,order_id,operation,method,account_id,mode,amount,currency,idempotency_key,fingerprint,provider_ref,provider_observed_at) VALUES($1,$2,$3,$4,$5,$6,500,'USD',$7,$7,$7,$8::timestamptz)", s, o, op, method, acct, mode, ref, observed);
  await pay(A, OA, 'stripe', 'pi_dup', 'sa', 'live'); await pay(B, OB, 'stripe', 'pi_dup', 'sb', 'test'); await pay(A, OA, 'stripe', 'pi_a', null, null); await pay(A, OA, 'nmi', 'tx_1', 'na', 'test'); await pay(B, OB, 'nmi', 'tx_2', 'nb', 'live');
  await att(A, OA, 'nmi', 'charge', 'tx_att', 'na', 'test'); await att(B, OB, 'nmi', 'charge', 'tx_1', 'nb', 'test'); await att(B, OB, 'sezzle', 'session', 'sz_1', 'zb', 'test'); await att(A, OA, 'stripe', 'intent', 'pi_obs', 'stripe', 'test', '2026-01-02T03:04:05.678Z');
  await seed("INSERT INTO subscription(store_id,stripe_subscription_id) VALUES($1,'sub_a')", A);
  const acct = (a: any) => ({ accountId: a.accountId, storeId: a.storeId, method: a.method, mode: a.mode, keys: [a.securityKey ?? '', a.tokenizationKey ?? '', a.publicKey ?? '', a.privateKey ?? ''] });
  for (const store of [A, B]) for (const method of ['nmi', 'sezzle'] as const) { for (const mode of ['test', 'live', undefined] as const) rows.push({ kind: 'named', in: { store, method, mode: mode ?? '' }, ...await attempt(async () => acct(await resolveGatewayAccount(store, method, 'db', mode))) });
    for (const config of [{}, null, { payments: { [method]: { mode: 'live' } } }, { paymentAccounts: { [method]: 'x' } }]) rows.push({ kind: 'forstore', in: { store, method, config }, ...await attempt(async () => acct(await resolveConfiguredGatewayAccount(store, method, config))) }); }
  for (const store of [A, B]) for (const mode of ['test', 'live'] as const) rows.push({ kind: 'stripe', in: { store, mode }, ...await attempt(async () => { const c = await resolveStripeCreds(store, mode); return [c.secretKey ?? '', c.webhookSecret ?? '', c.publishableKey ?? '']; }) });
  for (const provider of ['stripe', 'nmi', 'sezzle', 'paypal']) for (const paymentRef of ['', 'pi_dup', ' pi_a ', 'pi_a', 'tx_1', 'tx_2', 'tx_att', 'sz_1', 'zzz', 'x'.repeat(201)]) for (const [subscriptionRef, accountRef] of [['', ''], ['sub_a', ''], ['', 'na'], ['', 'nb'], ['', 'sa'], ['sub_a', 'nb']]) for (const mode of ['', 'test', 'live', 'other'])
    rows.push({ kind: 'tenant', in: { provider, paymentRef, subscriptionRef, accountRef, mode }, out: (await resolveStoreForGatewayEvent(provider as 'stripe', { paymentRef, subscriptionRef, accountRef, mode: (mode || null) as 'test' }))?.storeId ?? '' });
  const observe = async (store: string, key: any, status: string, at: string) => { const moved = await withStore(store, (tx) => recordProviderObservation(tx, key.ref ? { storeId: store, method: key.method, operation: key.operation, providerRef: key.ref } : key, { status, observedAt: new Date(at) }));
    const { rows: [r] } = await owner.query("SELECT provider_status AS s, to_char(provider_observed_at AT TIME ZONE 'UTC','YYYY-MM-DD HH24:MI:SS.US') AS at FROM payment_attempt WHERE provider_ref='pi_obs'"); rows.push({ kind: 'observe', in: { store, key, status, at }, out: { moved, status: r.s, at: r.at } }); };
  const k = { ref: 'pi_obs', method: 'stripe', operation: 'intent' };
  await observe(A, k, 'old', '2026-01-02T03:04:05.677Z'); await observe(A, k, 'same', '2026-01-02T03:04:05.678Z'); await observe(A, k, 'new', '2026-02-01T00:00:00.001Z'); await observe(A, { ...k, operation: 'charge' }, 'x', '2026-03-01T00:00:00Z'); await observe(B, k, 'other store', '2026-03-01T00:00:00Z'); await observe(A, { attemptId: '00000000-0000-4000-8000-000000000000' }, 'x', '2026-03-01T00:00:00Z');
  await owner.query('DELETE FROM payment_attempt WHERE store_id = ANY($1)', [[A, B]]); save('database', rows);
}, 120_000);
