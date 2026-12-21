/**
 * Differential corpus for sessions: random rows are written to a disposable database, the real TypeScript functions act on
 * them, and the result plus every row they could have changed is recorded. The Go test inserts the same rows, runs its own
 * functions and must end with the same result and the same rows. The process clock is fixed; database clocks are not, so
 * rows judged by the database clock lie years away from it.
 */
import { createHash } from 'node:crypto';
import { writeFileSync } from 'node:fs';
import { it, vi } from 'vitest';
import pg from 'pg';

let seed = Number(process.env.FUZZ_SEED ?? 1);
const N = Number(process.env.FUZZ_N ?? 300);
const rnd = () => { seed |= 0; seed = seed + 0x6D2B79F5 | 0; let t = Math.imul(seed ^ seed >>> 15, 1 | seed); t = t + Math.imul(t ^ t >>> 7, 61 | t) ^ t; return ((t ^ t >>> 14) >>> 0) / 4294967296; };
const int = (lo: number, hi: number) => lo + Math.floor(rnd() * (hi - lo + 1));
const pick = <T>(xs: readonly T[]): T => xs[int(0, xs.length - 1)]!;
const chance = (p: number) => rnd() < p;
const uuid = () => { const h = Array.from({ length: 32 }, () => '0123456789abcdef'[int(0, 15)]).join(''); return `${h.slice(0, 8)}-${h.slice(8, 12)}-4${h.slice(13, 16)}-8${h.slice(17, 20)}-${h.slice(20)}`; };
const token = () => Array.from({ length: 64 }, () => '0123456789abcdef'[int(0, 15)]).join('');
const sha = (t: string) => createHash('sha256').update(t).digest('hex');
/** FUZZ_SAMPLE=1 keeps one row for each combination of what decides the outcome: the checked-in file. */
const SAMPLE = process.env.FUZZ_SAMPLE === '1', seen = new Set<string>();
const NOW = 1766318400123, H = 3600_000, D = 24 * H;
/** An instant with microseconds below the millisecond, which one engine drops when it reads it. */
const at = (ms: number, us = pick([0, 0, 1, 499, 500, 999])) => new Date(ms).toISOString().replace('Z', String(us).padStart(3, '0') + 'Z');
const FAR = Date.UTC(2090, 0, 1), PAST = Date.UTC(2020, 0, 1);
type Row = [string, Record<string, unknown>];

it('writes the corpus', async () => {
  if (!/@127\.0\.0\.1:55432\/\w+_test$/.test(process.env.OWNER_URL ?? '')) throw new Error('refusing a database outside the sandbox');
  const owner = new pg.Client(process.env.OWNER_URL); await owner.connect();
  const insert = async ([table, row]: Row) => { const k = Object.keys(row).map((c) => `"${c}"`).join(','); await owner.query(`INSERT INTO "${table}" (${k}) SELECT ${k} FROM jsonb_populate_record(NULL::"${table}", $1::jsonb)`, [JSON.stringify(row)]); };
  const DUMP = `SELECT jsonb_build_object(
    'session', (SELECT jsonb_agg(to_jsonb(s) ORDER BY s.token_hash) FROM session s WHERE s.admin_user_id = ANY($1::uuid[]) OR s.customer_id = ANY($1::uuid[])),
    'admin', (SELECT jsonb_agg(to_jsonb(a) ORDER BY a.id) FROM admin_user a WHERE a.id = ANY($1::uuid[])),
    'token', (SELECT jsonb_agg(to_jsonb(t) ORDER BY t.id) FROM admin_api_token t WHERE t.admin_user_id = ANY($1::uuid[]))) AS d`;
  const out: string[] = [];
  const ENVS: Record<string, string>[] = [{}, { ADMIN_REQUIRE_TOTP: 'privileged', ADMIN_SESSION_IDLE_HOURS: '0', SESSION_RENEWABLE: 'true', SESSION_TTL_DAYS: '365' }, { ADMIN_REQUIRE_TOTP: 'all', ADMIN_SESSION_IDLE_HOURS: '0.5', ADMIN_SESSION_TTL_DAYS: '0.1', SESSION_RENEW_WINDOW_DAYS: '400', SESSION_RENEWABLE: 'true' }];
  for (const env of ENVS) {
    vi.resetModules(); for (const k of Object.keys(process.env)) if (/^(SESSION_|ADMIN_)/.test(k)) delete process.env[k]; Object.assign(process.env, env, { NODE_ENV: 'test' });
    const A = await import('../src/auth/admin-session.js'), T = await import('../src/auth/admin-api-token.js'), C = await import('../src/auth/session.js'), db = await import('../src/db/client.js');
    vi.useFakeTimers({ toFake: ['Date'] }); vi.setSystemTime(NOW);
    /** Generated values (ids, tokens, database clock) become fixed words. */
    const tidy = (d: any, known: Set<string>) => { for (const list of Object.values(d) as any[]) for (const r of list ?? []) { if (r.id && !known.has(r.id)) { r.id = 'new'; r.token_hash = 'new'; r.created_at = 'new'; } } return d; };
    const run = async (op: string, args: any, rows: Row[], ids: string[], f: () => Promise<unknown>, why = '') => {
      await owner.query('UPDATE admin_user SET is_installation_admin = false WHERE is_installation_admin'); // an index allows one
      for (const r of rows) await insert(r);
      const res = await f().then((r) => r ?? null);
      const key = [op, ENVS.indexOf(env), why, res === null || res === false].join('|'); if (SAMPLE && seen.has(key)) return; seen.add(key);
      const known = new Set(rows.map((r) => r[1].id as string).filter(Boolean));
      const { rows: [d] } = await owner.query(DUMP, [ids]);
      out.push(JSON.stringify({ op, env, args, rows, ids, out: res, after: tidy(d.d, known) }));
    };
    const stores = async (n: number): Promise<{ ids: string[]; rows: Row[] }> => { const rows: Row[] = Array.from({ length: n }, () => { const id = uuid(); return ['store', { id, slug: 's-' + id, name: 'Synthetic', currency: pick(['USD', 'EUR']), tax_rate: int(0, 2000), shipping_taxable: chance(0.5), config: pick([null, {}, { security: { requireTotp: pick([true, false, 'true', null]) } }, { security: 'x' }, { auth: { renewable: pick([true, false]), sessionTtlDays: pick([1, 30, 90, 0]), sessionRenewWindowDays: pick([1, 7, 60]) } }]) }]; }); return { ids: rows.map((r) => r[1].id as string), rows }; };

    // ── customers ──
    for (let i = 0; i < N; i++) {
      const st = await stores(2), cust = uuid(), sid = uuid(), tok = token(), rows: Row[] = [...st.rows];
      const opt = (v: unknown) => chance(0.4) ? null : v;
      rows.push(['customer', { id: cust, store_id: st.ids[0], email: `c-${cust}@example.test`, title: opt('Dr'), first_name: opt('Ana'), last_name: opt('Bé'), phone: opt('+1'), email_verified: chance(0.5), active_verifications: pick([null, [], ['MILITARY', 'x']]), password_hash: opt('$h'), deleted_at: chance(0.3) ? at(NOW - D) : null }]);
      const exp = NOW + pick([-D, -1, 0, 1, H, 6 * D, 7 * D, 8 * D, 30 * D, 400 * D, 800 * D]), legacy = chance(0.6) ? null : NOW + pick([-D, -1, 0, 1, D, 60 * D]);
      rows.push(['session', { id: sid, store_id: pick([st.ids[0], st.ids[0], st.ids[0], st.ids[1], null]), customer_id: cust, token_hash: sha(tok), expires_at: at(exp), created_at: at(NOW - D), legacy_expires_at: legacy === null ? null : at(legacy) }]);
      const scope = chance(0.9) ? st.ids[0]! : st.ids[1]!, use = chance(0.95) ? tok : token(), mode = pick(['window', 'window', 'force', 'never']);
      if (chance(0.3)) { // the imported-session bootstrap
        const auth = chance(0.9);
        rows.push(['legacy_session_grant', { id: uuid(), store_id: st.ids[0], source_key: 'k', source_session_id: sid, source_user_id: auth ? 'u' : null, source_customer_id: auth ? 'c' : null, token_hash: sha(tok), authenticated: auth, customer_id: auth ? cust : null, session_id: auth && chance(0.9) ? sid : null, expires_at: at(NOW + pick([-D, 0, 1, D, 90 * D])), created_at: at(NOW - D) }]);
        await run('resolveLegacy', { scope, use }, rows, [cust], () => db.withStore(scope, (tx) => C.resolveLegacySession(tx, scope, use)), String(use === tok));
      } else if (chance(0.15)) await run('createSession', { scope: st.ids[0], cust }, rows, [cust], () => db.withStore(st.ids[0]!, async (tx) => { const t = await C.createSession(tx, st.ids[0]!, cust); return t.length; }));
      else if (chance(0.1)) await run('deleteSession', { scope, use }, rows, [cust], () => db.withStore(scope, async (tx) => { await C.deleteSession(tx, use); return null; }));
      else await run('resolveCustomer', { scope, use, mode }, rows, [cust], () => db.withStore(scope, (tx) => C.resolveCustomer(tx, use, mode === 'force', mode === 'never' ? { renew: false } : {})), use === tok && scope === st.ids[0] ? [mode, legacy === null ? '' : legacy > NOW ? 'live' : 'dead', exp - NOW <= 0 ? exp - NOW : exp - NOW < 8 * D ? 'near' : 'far'].join() : 'other');
    }

    // ── admins and agents ──
    const admin = async (o: { live?: boolean } = {}) => {
      const st = await stores(2), id = uuid(), other = uuid(), tokId = uuid(), sid = uuid(), sid2 = uuid(), tok = token(), tok2 = token(), api = 'sra_' + token(), rows: Row[] = [...st.rows];
      const kind = chance(o.live ? 0 : 0.45) ? 'agent' : 'human', epoch = int(0, 3), totp = chance(0.3) ? 'PLAINSECRET' : null, hash = chance(0.95) ? '$hash' : null;
      rows.push(['admin_user', { id, email: `a-${id}@example.test`, kind, password_hash: hash, totp_secret: totp, created_at: at(PAST), is_installation_admin: chance(0.3), security_epoch: epoch, passkey_review_required: chance(0.15) }], ['admin_user', { id: other, email: `o-${other}@example.test`, kind: 'agent', created_at: at(PAST), is_installation_admin: false, security_epoch: 0, passkey_review_required: false }]);
      const grants = kind === 'agent' ? pick([1, 1, 1, 1, 1, 0, 2]) : pick([0, 1, 1, 2]);
      for (let g = 0; g < grants; g++) rows.push(['admin_user_store', { admin_user_id: id, store_id: st.ids[g], role: kind === 'agent' ? pick(['staff', 'manager', 'read_only', 'staff', 'owner']) : pick(['owner', 'manager', 'staff', 'read_only']), permissions: pick([null, {}, { refunds: true }, { refunds: false, x: 'true' }]) }]);
      const passkeys = chance(0.25) ? 1 : 0; for (let p = 0; p < passkeys; p++) rows.push(['admin_passkey_credential', { id: uuid(), admin_user_id: id, rp_id: 'x', credential_id: uuid(), public_key: '\\x00', counter: 0, transports: [], device_type: 'd', backed_up: false, label: 'l', epoch: 0, created_at: at(PAST) }]);
      const code = chance(0.3) ? uuid() : null, usedAt = NOW - 1000; if (code) rows.push(['admin_recovery_code', { id: code, admin_user_id: id, code_hash: code, used_at: chance(0.8) ? at(usedAt) : null, created_at: at(PAST) }]);
      const texp = pick([null, null, NOW + D, FAR, NOW, NOW - 1, NOW + 1]);
      rows.push(['admin_api_token', { id: tokId, admin_user_id: chance(0.9) ? id : other, store_id: chance(0.9) ? st.ids[0] : st.ids[1], name: 'n', token_hash: sha(api), created_at: at(PAST), expires_at: texp === null ? null : at(texp), revoked_at: chance(0.1) ? at(PAST) : null, last_used_at: pick([null, at(PAST), at(FAR)]) }]);
      const seen = o.live ? pick([null, at(PAST), at(FAR), at(FAR)]) : pick([null, at(NOW), at(NOW - 60000), at(NOW - 60001, 0), at(NOW - 59999), at(NOW - 30 * 60000), at(NOW - 30 * 60000 - 1), at(NOW - 12 * H), at(NOW - 12 * H - 1), at(NOW - 13 * H)]);
      const stepAt = pick([null, NOW - 1000, NOW - 5 * 60000, NOW - 5 * 60000 - 1, NOW - H]), stepEpoch = pick([null, epoch, epoch, epoch, epoch + 1]);
      const exp = o.live ? pick([FAR, FAR, FAR, PAST]) : NOW + pick([-D, -1, 0, 1, D, D, D, D]);
      rows.push(['session', { id: sid, admin_user_id: id, token_hash: sha(tok), expires_at: at(exp), created_at: at(o.live ? FAR : NOW - pick([1000, H, 11 * H, 13 * H])), last_seen_at: seen, step_up_at: stepAt === null ? null : at(stepAt), step_up_epoch: stepAt === null ? null : stepEpoch, api_token_id: chance(kind === 'agent' ? 0.92 : 0.05) ? tokId : null, handoff_client_id: chance(0.1) ? 'hub' : null }]);
      rows.push(['session', { id: sid2, admin_user_id: id, token_hash: sha(tok2), expires_at: at(FAR), created_at: at(NOW - H), step_up_at: chance(0.5) ? at(NOW - 5000) : null, step_up_epoch: epoch }]);
      const snap: any = { epoch: chance(0.9) ? epoch : epoch + 1, totpVersion: chance(0.9) ? totp : 'OTHER', ...(code && chance(0.8) ? { receipt: { id: chance(0.8) ? code : uuid(), usedAt: usedAt + (chance(0.9) ? 0 : 1) } } : {}) };
      // What a decision depends on, for FUZZ_SAMPLE; only its first failing condition counts for the credential operations.
      const s1 = rows.at(-2)![1] as any, tk = rows.at(-3)![1] as any, off = (v: string | null) => v === null ? null : new Date(v).getTime() - NOW;
      const why = [kind, grants, s1.api_token_id !== null, off(s1.last_seen_at) ?? off(s1.created_at), exp <= NOW, s1.handoff_client_id, tk.admin_user_id === id && tk.store_id === st.ids[0], !!tk.revoked_at, kind === 'agent' && rows.some((r) => r[0] === 'admin_user_store' && r[1].role === 'owner')].join();
      const live = exp === FAR, passkey = passkeys > 0, step = [stepAt === null ? null : stepAt - NOW, stepEpoch === epoch].join();
      return { why, live, passkey, step, totp, epoch, id, tok: chance(0.95) ? tok : token(), api: chance(0.95) ? api : 'sra_x' + token(), rows, ids: [id, other], hash: chance(0.95) ? '$hash' : '$old', snap, step: { stepUpAt: stepAt === null || chance(0.05) ? null : stepAt + (chance(0.95) ? 0 : 1), stepUpEpoch: stepAt === null ? null : stepEpoch }, store: st.ids[0]! };
    };
    const real = (s: any) => s && { ...s, ...(s.receipt ? { receipt: { id: s.receipt.id, usedAt: new Date(s.receipt.usedAt) } } : {}), ...('stepUpAt' in s ? { stepUpAt: s.stepUpAt === null ? null : new Date(s.stepUpAt) } : {}) };
    const facts = (a: any, c: any, extra: unknown[]) => [a.hash === '$hash' ? '' : 'hash', a.live ? '' : 'dead', c ? [c.epoch === a.epoch ? '' : 'epoch', c.totpVersion === a.totp ? '' : 'totp', c.receipt ? 'receipt' : ''].join() : 'none', ...extra].join('/');
    const principal = (p: any) => p && { ...p, stores: [...p.stores].sort((a: any, b: any) => a.slug < b.slug ? -1 : 1) };
    for (let i = 0; i < N * 2; i++) { const a = await admin(); await run('resolveAdmin', { use: a.tok }, a.rows, a.ids, async () => principal(await A.resolveAdmin(a.tok)), a.why); }
    for (let i = 0; i < N / 2; i++) { const a = await admin(); await run('resolveAgent', { use: a.api }, a.rows, a.ids, async () => principal(await T.resolveAgentByToken(a.api))); }
    for (let i = 0; i < N; i++) { const a = await admin({ live: true }), c = chance(0.8) ? a.snap : null, second = chance(0.4), rehash = chance(0.5) ? '$new' : null;
      await run('signIn', { id: a.id, hash: a.hash, second, captured: c, rehash }, a.rows, a.ids, async () => !!(await A.createAdminSessionIfCredential(a.id, a.hash, second, c ? { ...real(c), ...(rehash ? { rehashTo: rehash } : {}) } : undefined)), facts(a, c, [second, a.passkey, a.totp])); }
    for (let i = 0; i < N; i++) { const a = await admin({ live: true }), c = chance(0.8) ? { ...a.snap, ...a.step } : null;
      await run('changePassword', { id: a.id, hash: a.hash, use: a.tok, captured: c }, a.rows, a.ids, () => A.changeAdminPassword(a.id, a.hash, '$new', a.tok, c ? real(c) : undefined), facts(a, c, [a.step])); }
    for (let i = 0; i < N; i++) { const a = await admin({ live: true }); await run('stepUp', { id: a.id, use: a.tok, hash: a.hash, captured: a.snap }, a.rows, a.ids, () => A.markStepUpVerifiedIfCurrent(a.id, a.tok, { ...real(a.snap), passwordHash: a.hash }), facts(a, a.snap, [])); }
    for (let i = 0; i < N / 10; i++) {
      let a = await admin({ live: true }); await run('revokeOthers', { id: a.id, use: a.tok }, a.rows, a.ids, () => A.revokeOtherAdminSessions(a.id, a.tok));
      a = await admin({ live: true }); await run('rehash', { id: a.id, hash: a.hash }, a.rows, a.ids, () => A.rehashAdminPasswordIfUnchanged(a.id, a.hash, '$new'));
      a = await admin({ live: true }); const e = pick([null, 2]); await run('markStepUp', { use: a.tok, epoch: e }, a.rows, a.ids, async () => { await A.markStepUpVerified(a.tok, e); return null; });
      a = await admin({ live: true }); await run('createAdmin', { id: a.id }, a.rows, a.ids, async () => (await A.createAdminSession(a.id)).length);
      a = await admin({ live: true }); await run('deleteAdmin', { use: a.tok }, a.rows, a.ids, async () => { await A.deleteAdminSession(a.tok); return null; });
      a = await admin(); await run('revokeAgent', { id: a.id, scope: a.store }, a.rows, a.ids, () => db.withStore(a.store, (tx) => T.revokeAgentTokens(tx, a.id, a.store)));
    }
    vi.useRealTimers(); await db.closePools();
  }
  await owner.end();
  writeFileSync(process.env.FUZZ_OUT! + '/rows.jsonl', out.join('\n') + '\n');
}, 1200000);
