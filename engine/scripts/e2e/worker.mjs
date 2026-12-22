/** A TypeScript and a Go worker on one busy database.
 *    worker.mjs soak <minutes>   both work side by side; afterwards: no lease held by two, no message twice, none lost, no
 *                                lease left, memory flat
 *    worker.mjs crash            kills one worker before and after a send, and lets the other engine's worker take over
 *  Environment: DATABASE_URL (runtime role), OWNER_DATABASE_URL, TS_MAIN (dist/index.js), GO_ENGINE, SELLRIGHT_MIGRATIONS_DIR.
 *  The database is a sandbox clone; everything listens on the loopback interface; only processes started here are signalled. */
import { spawn } from 'node:child_process';
import http from 'node:http';
import net from 'node:net';
import { createHmac } from 'node:crypto';
import { closeSync, openSync, readFileSync } from 'node:fs';
import { createRequire } from 'node:module';
import { setTimeout as sleep } from 'node:timers/promises';
const pg = createRequire(process.env.TS_MAIN)('pg');
const [, , mode, arg] = process.argv, OUT = process.env.OUT_DIR ?? '/tmp';
const owner = new pg.Pool({ connectionString: process.env.OWNER_DATABASE_URL, max: 4 });
const sql = async (q, a) => (await owner.query(q, a)).rows;
const problems = []; const fail = (m) => { problems.push(m); console.error('FAIL', m); };
const STORE = 'aaaaaaaa-0000-4000-8000-0000000000aa', HOOK = 'aaaaaaaa-0000-4000-8000-0000000000ab', SECRET = 'whsec-harness';

// ── receivers: what they accepted, by message id
const hooks = new Map(), mails = new Map(), tries = { hooks: 0, mails: 0 }; let onHook = null, onMail = null, flaky = false;
const count = (m, k) => m.set(k, (m.get(k) ?? 0) + 1);
const unlucky = (k) => flaky && !unlucky.seen.has(k) && /[05]$/.test(k) && (unlucky.seen.add(k), true); unlucky.seen = new Set();
const receiver = http.createServer((q, r) => { let b = ''; q.on('data', (d) => { b += d; }); q.on('end', async () => {
  tries.hooks++; const m = JSON.parse(b);
  if (createHmac('sha256', SECRET).update(b).digest('hex') !== q.headers['x-sr-signature'] || q.headers['x-sr-topic'] !== m.topic) fail(`webhook ${m.id}: bad signature`);
  if (onHook && await onHook('before', m.id) === 'dead') return q.socket.destroy();
  if (unlucky(`h${m.payload.n}`)) { r.statusCode = 503; return r.end(); }
  count(hooks, m.id); if (onHook) await onHook('after', m.id); r.end('{}'); }); });
const relay = net.createServer((c) => { let buf = '', body = false, id = ''; const say = (s) => c.writable && c.write(s + '\r\n'); c.on('error', () => undefined); say('220 harness');
  c.on('data', async (d) => { buf += d; for (;;) {
    if (body) { const i = buf.indexOf('\r\n.\r\n'); if (i < 0) return; const text = buf.slice(0, i); buf = buf.slice(i + 5); body = false; id = /^Subject: (\S+)/m.exec(text)[1]; count(mails, id); if (onMail) await onMail('after', id); say('250 queued'); continue; }
    const i = buf.indexOf('\r\n'); if (i < 0) return; const l = buf.slice(0, i); buf = buf.slice(i + 2);
    if (/^EHLO/.test(l)) say('250 harness'); else if (/^MAIL/.test(l)) { tries.mails++; if (onMail && await onMail('before') === 'dead') return c.destroy(); say('250 ok'); } else if (/^RCPT/.test(l)) say(unlucky(`m${/<n(\d+)@/.exec(l)?.[1]}`) ? '451 greylisted' : '250 ok');
    else if (/^DATA/.test(l)) { say('354 go'); body = true; } else say('250 ok'); } }); });
await new Promise((ok) => receiver.listen(0, '127.0.0.1', ok)); await new Promise((ok) => relay.listen(0, '127.0.0.1', ok));

// ── the workers
const shared = { PATH: process.env.PATH, HOME: process.env.HOME, HOST: '127.0.0.1', JOBS_ENABLED: '1', DATABASE_URL: process.env.DATABASE_URL, DATABASE_URL_NONOWNER: process.env.DATABASE_URL, SMTP_HOST: '127.0.0.1', SMTP_PORT: String(relay.address().port), SMTP_FROM: 'shop@example.com',
  STOREFRONT_URL: 'http://localhost:4300', HARNESS_RECEIVERS: `127.0.0.1:${receiver.address().port}`, JOBS_FAST_INTERVAL_MS: process.env.FAST ?? '1500', JOBS_WEBHOOK_REAPER_APPLY: '1', JOBS_RELEASE_STALE_APPLY: '1', JOBS_TRASH_ABANDONED_APPLY: '1', RATE_LIMIT_BACKEND: 'postgres', PGPOOL_MAX: '6', SHUTDOWN_TIMEOUT_MS: '20000', METRICS_ACCESS: 'loopback' };
const engines = {
  ts: { port: 47281, cmd: process.execPath, args: ['--import', new URL('./worker-preload.mjs', import.meta.url).pathname, process.env.TS_MAIN], env: { NODE_ENV: 'development', PGAPPNAME: 'soak-ts' } },
  go: { port: 47282, cmd: process.env.GO_ENGINE, args: ['worker'], env: { NODE_ENV: 'test', PGAPPNAME: 'soak-go', SELLRIGHT_MIGRATIONS_DIR: process.env.SELLRIGHT_MIGRATIONS_DIR } },
};
async function start(name) {
  const e = engines[name], log = openSync(`${OUT}/worker-${name}.log`, 'a');
  const p = spawn(e.cmd, e.args, { env: { ...shared, ...e.env, PORT: String(e.port) }, stdio: ['ignore', log, log], cwd: new URL('..', `file://${process.env.TS_MAIN}`).pathname }); closeSync(log);
  p.exited = new Promise((ok) => p.on('exit', (code, signal) => { p.over = true; ok({ code, signal }); }));
  for (let i = 0; i < 300 && !p.over; i++) { try { const r = await fetch(`http://127.0.0.1:${e.port}/v1/readyz`); if (r.ok) return p; } catch { /* not yet */ } await sleep(100); }
  throw new Error(`${name} did not start: see ${OUT}/worker-${name}.log`);
}
const rss = (p) => { try { return Number(/VmRSS:\s+(\d+)/.exec(readFileSync(`/proc/${p.pid}/status`, 'utf8'))[1]) / 1024; } catch { return 0; } };

await sql('TRUNCATE store CASCADE');
await sql(`INSERT INTO store (id, slug, name, currency, config) VALUES ($1, 'soak', 'Soak', 'USD', '{}')`, [STORE]);
await sql(`INSERT INTO webhook_endpoint (id, store_id, url, topics, secret) VALUES ($1, $2, 'http://hooks.example/in', '{"*"}', $3)`, [HOOK, STORE, SECRET]);
await sql(`DELETE FROM scheduler_lease`);
await sql(`DROP TABLE IF EXISTS lease_log; CREATE TABLE lease_log (n bigserial, at timestamptz DEFAULT clock_timestamp(), op text, name text, token text, holder text, expires timestamptz);
  CREATE OR REPLACE FUNCTION lease_note() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER AS $f$ BEGIN
    IF TG_OP = 'DELETE' THEN INSERT INTO lease_log (op, name, token, holder, expires) VALUES ('free', OLD.name, OLD.token::text, OLD.holder, OLD.expires_at); RETURN OLD; END IF;
    INSERT INTO lease_log (op, name, token, holder, expires) VALUES (CASE WHEN TG_OP = 'INSERT' OR OLD.token <> NEW.token THEN 'take' ELSE 'renew' END, NEW.name, NEW.token::text, NEW.holder, NEW.expires_at); RETURN NEW; END $f$;
  DROP TRIGGER IF EXISTS lease_note ON scheduler_lease; CREATE TRIGGER lease_note AFTER INSERT OR UPDATE OR DELETE ON scheduler_lease FOR EACH ROW EXECUTE FUNCTION lease_note()`);
let n = 0;
const mail = async (k = 1) => { for (let i = 0; i < k; i++) { n++; await sql(`INSERT INTO email_outbox (store_id, kind, recipient, payload) VALUES ($1, 'k', 'x', $2)`, [STORE, { to: `n${n}@example.com`, from: 'shop@example.com', subject: `mail-${n} x`, text: 't', html: '<p>t</p>' }]); } return `mail-${n}`; };
const hook = async (k = 1) => { let id; for (let i = 0; i < k; i++) { n++; id = (await sql(`INSERT INTO webhook_delivery (store_id, endpoint_id, topic, payload) VALUES ($1, $2, 'order.paid', $3) RETURNING id`, [STORE, HOOK, { n }]))[0].id; } return id; };
const cartRow = () => sql(`WITH c AS (INSERT INTO cart (store_id, token, status, updated_at, expires_at) VALUES ($1, gen_random_uuid()::text, 'active', now() - interval '40 days', now() + interval '1 day') RETURNING id) INSERT INTO cart_line (store_id, cart_id, sku, quantity) SELECT $1, id, 'S', 1 FROM c`, [STORE]);

/** One holder at a time: a lease is taken only after it was given back, or after its term had ended. */
async function leasesHeldByOne() {
  const open = new Map(), taken = {}; let late = 0;
  for (const r of await sql('SELECT * FROM lease_log ORDER BY n')) {
    const cur = open.get(r.name);
    if (r.op === 'take') { if (cur && cur.expires > r.at) fail(`${r.name} was held by ${cur.holder} when ${r.holder} took it`); if (cur) late++; open.set(r.name, r); (taken[r.name] ??= {})[r.holder.split(':').at(-1)] = ((taken[r.name] ??= {})[r.holder.split(':').at(-1)] ?? 0) + 1; }
    else if (!cur || cur.token !== r.token) fail(`${r.name}: ${r.op} by ${r.holder}, who does not hold it`);
    else if (r.op === 'renew') cur.expires = r.expires; else open.delete(r.name);
  }
  return { taken, late, left: [...open.keys()] };
}

if (mode === 'soak') {
  flaky = true; const ts = await start('ts'), go = await start('go'), who = { [ts.pid]: 'ts', [go.pid]: 'go' };
  const end = Date.now() + Number(arg) * 60_000, memory = { ts: [], go: [] }; let next = 0;
  while (Date.now() < end) {
    await Promise.all([mail(2), hook(2), ...(n % 5 ? [] : [cartRow()]), ...(n % 3 ? [] : [sql(`SELECT pg_notify('email_wake', ''), pg_notify('store_cache_invalidate', '{"slug":"soak"}')`)])]);
    if (Date.now() > next) { next = Date.now() + 10_000; memory.ts.push(rss(ts)); memory.go.push(rss(go)); }
    if (ts.over || go.over) { fail(`a worker ended: ts ${ts.over}, go ${go.over}`); break; }
    await sleep(120);
  }
  // Refused messages wait a minute or half of one; they are due again at once here.
  for (let i = 0; i < 90; i++) { await sql(`UPDATE email_outbox SET next_attempt_at = now() WHERE status = 'pending'`); await sql(`UPDATE webhook_delivery SET next_attempt_at = now() WHERE status = 'pending'`); await sleep(1000);
    const [r] = await sql(`SELECT (SELECT count(*) FROM email_outbox WHERE status <> 'sent')::int + (SELECT count(*) FROM webhook_delivery WHERE status <> 'delivered')::int AS n`); if (!r.n) break; }
  for (const p of [ts, go]) p.kill('SIGTERM'); const ends = await Promise.all([ts.exited, go.exited]);
  if (ends.some((e) => e.code !== 0)) fail(`exit ${JSON.stringify(ends)}`);
  const [rows] = await sql(`SELECT (SELECT count(*) FROM email_outbox)::int AS mails, (SELECT count(*) FROM email_outbox WHERE status <> 'sent')::int AS mails_left, (SELECT sum(attempts) FROM email_outbox)::int AS mail_tries, (SELECT count(*) FROM webhook_delivery)::int AS hooks, (SELECT count(*) FROM webhook_delivery WHERE status <> 'delivered')::int AS hooks_left, (SELECT sum(attempts) FROM webhook_delivery)::int AS hook_tries, (SELECT count(*) FROM scheduler_lease)::int AS leases`);
  const twice = (m) => [...m].filter(([, k]) => k > 1).length, l = await leasesHeldByOne(), by = {};
  for (const [name, holders] of Object.entries(l.taken)) for (const [pid, k] of Object.entries(holders)) (by[name] ??= { ts: 0, go: 0 })[who[pid]] = k;
  if (rows.mails_left || rows.hooks_left) fail(`not delivered: ${rows.mails_left} mails, ${rows.hooks_left} webhooks`);
  if (twice(mails) || twice(hooks)) fail(`twice: ${twice(mails)} mails, ${twice(hooks)} webhooks`);
  if (mails.size !== rows.mails || hooks.size !== rows.hooks) fail(`received ${mails.size} of ${rows.mails} mails, ${hooks.size} of ${rows.hooks} webhooks`);
  if (tries.mails !== rows.mail_tries || tries.hooks !== rows.hook_tries) fail(`tries: ${tries.mails} mails for ${rows.mail_tries} recorded, ${tries.hooks} webhooks for ${rows.hook_tries}`);
  if (rows.leases || l.left.length || l.late) fail(`${rows.leases} leases left, ${l.left}, ${l.late} taken over`);
  const half = (a) => { const avg = (x) => x.reduce((p, q) => p + q, 0) / x.length, k = Math.floor(a.length / 3); return { first: Math.round(avg(a.slice(k, 2 * k))), last: Math.round(avg(a.slice(2 * k))), peak: Math.round(Math.max(...a)) }; };
  const mem = { ts: half(memory.ts), go: half(memory.go) }; if (mem.go.last > mem.go.first * 1.25 + 5) fail(`the Go worker's memory grew: ${JSON.stringify(mem.go)}`);
  console.log(JSON.stringify({ minutes: Number(arg), ...rows, received: { mails: mails.size, hooks: hooks.size }, twice: { mails: twice(mails), hooks: twice(hooks) }, passes: by, memory_mb: mem, problems }, null, 1));
} else {
  const results = [];
  for (const [dies, takes] of [['go', 'ts'], ['ts', 'go'], ['go', 'go']]) for (const kind of ['mail', 'webhook']) for (const when of ['before', 'after']) {
    hooks.clear(); mails.clear(); const p = await start(dies); let dead = false, id;
    const act = async (stage) => { if (!dead && stage === when) { dead = true; p.kill('SIGKILL'); await p.exited; return 'dead'; } };
    if (kind === 'mail') onMail = act; else onHook = act;
    id = kind === 'mail' ? await mail() : await hook();
    for (let i = 0; i < 300 && !dead; i++) await sleep(100); onMail = onHook = null; if (!dead) { fail(`${dies} never sent the ${kind}`); p.kill('SIGKILL'); continue; }
    const t = kind === 'mail' ? 'email_outbox' : 'webhook_delivery';
    const [held] = await sql(`SELECT status, attempts FROM ${t} ORDER BY created_at DESC LIMIT 1`); if (held.status !== 'processing') fail(`${dies} died and its ${kind} is ${held.status}`);
    // The dead worker's lease and claim end by themselves after 60 s and 10 minutes. Here time is moved, not the rule.
    await sql(`UPDATE scheduler_lease SET expires_at = now() - interval '1 second'`); await sql(`UPDATE ${t} SET updated_at = now() - interval '11 minutes' WHERE status = 'processing'`);
    const q = await start(takes); let done;
    for (let i = 0; i < 600; i++) { [done] = await sql(`SELECT status, attempts FROM ${t} ORDER BY created_at DESC LIMIT 1`); if (['sent', 'delivered'].includes(done.status)) break; if (kind === 'webhook') await sql(`UPDATE webhook_delivery SET next_attempt_at = now() WHERE status = 'pending'`); await sleep(100); }
    q.kill('SIGTERM'); await q.exited;
    const got = kind === 'mail' ? mails.get(id) : hooks.get(id), want = when === 'before' ? 1 : 2; // after the send nobody can know: it goes again
    if (got !== want || !['sent', 'delivered'].includes(done.status)) fail(`${dies} died ${when} the ${kind}, ${takes} took over: received ${got}, want ${want}, row ${JSON.stringify(done)}`);
    results.push({ dies, takes, kind, when, received: got, attempts: done.attempts });
  }
  const l = await leasesHeldByOne(); console.log(JSON.stringify({ results, takenOverAfterCrash: l.late, problems }, null, 1));
}
receiver.close(); relay.close(); await owner.end(); process.exit(problems.length ? 1 : 0);
