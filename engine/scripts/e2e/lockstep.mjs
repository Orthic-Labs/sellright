/** Sends one request to both engines at a time and compares the answers: status, contract headers and body bytes. Values an
 *  engine makes up (ids, tokens, the time) are named by the order in which that engine first showed them, so a value that turns
 *  up in the wrong place still differs. journey.mjs and admin.mjs walk through it.
 *  The engines are the arguments: <baseTS> <baseGo>. */
import http from 'node:http';

const [, , ...bases] = process.argv;
const HEADERS = ['content-type', 'cache-control', 'vary', 'location', 'retry-after', 'x-request-id', 'etag', 'set-cookie', 'access-control-allow-origin', 'access-control-allow-credentials', 'access-control-allow-methods',
  'access-control-allow-headers', 'access-control-expose-headers', 'access-control-max-age', 'cache-tag', 'expires', 'content-disposition', 'last-modified', 'link', 'x-content-type-options', 'strict-transport-security'];
const started = Date.now();
export const arms = bases.map((base) => ({ base, names: new Map(), saved: {}, cookies: {} }));
let sent = 0, bad = 0; const resets = {};

function send(arm, c, n) {
  const u = new URL(arm.base), body = c.body === undefined ? undefined : typeof c.body === 'string' || Buffer.isBuffer(c.body) ? c.body : JSON.stringify(c.body);
  const headers = { 'x-request-id': `j-${n}`, 'x-store-slug': 'phase0-shop', 'x-real-ip': `198.51.100.${n % 250}`, ...(body === undefined ? {} : { 'content-type': 'application/json', 'content-length': Buffer.byteLength(body) }), ...c.headers };
  // A header may be made from what this engine answered before, such as the token of its own sign-in.
  for (const k of Object.keys(headers)) if (typeof headers[k] === 'function') headers[k] = headers[k](arm.saved);
  for (const k of Object.keys(headers)) if (headers[k] === null) delete headers[k];
  if (c.signedIn) { headers.cookie = Object.entries(arm.cookies).map(([k, v]) => `${k}=${v}`).join('; '); if (arm.cookies.sr_cust_csrf) headers['x-csrf-token'] = arm.cookies.sr_cust_csrf; }
  return new Promise((ok, no) => {
    let answered = false;
    const req = http.request({ host: u.hostname, port: u.port, method: c.method, path: c.path, headers }, (res) => {
      answered = true; const b = []; res.on('data', (d) => b.push(d)); res.on('end', () => {
        for (const set of res.headers['set-cookie'] ?? []) { const [k, v] = set.split(';')[0].split(/=(.*)/s); if (v) arm.cookies[k] = v; else delete arm.cookies[k]; }
        ok({ status: res.statusCode, headers: Object.fromEntries(HEADERS.map((h) => [h, res.headers[h] ?? null])), body: Buffer.concat(b).toString('utf8') });
      });
    });
    // An engine sometimes closes the connection on a body over its limit before the client has read the 413. Only
    // such a request is sent again, and finish() says how often.
    req.on('error', (e) => { if (answered) return; if (['ECONNRESET', 'EPIPE'].includes(e.code) && Buffer.byteLength(body ?? '') > 1e6 && (resets[arm.base] = (resets[arm.base] ?? 0) + 1) < 20) send(arm, c, n).then(ok, no); else no(e); });
    if (body !== undefined) req.write(body); req.end();
  });
}
function plain(arm, text) {
  // The database's own text of a time, as some lists show it.
  text = text.replace(/\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d+\+00/g, (m) => (Math.abs(Date.parse(m.replace(' ', 'T') + ':00') - started) < 864e5 ? '<now>' : m));
  const name = (kind) => (m) => { if (!arm.names.has(m)) arm.names.set(m, `<${kind}${arm.names.size}>`); return arm.names.get(m); };
  return text.replace(/\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3}Z/g, (m) => Math.abs(Date.parse(m) - started) < 40 * 864e5 && Date.parse(m) % 1000 ? `<day ${Math.round((Date.parse(m) - started) / 864e5)}>` : m)
    .replace(/[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[0-9a-f]{4}-[0-9a-f]{12}|\b[0-9a-f]{64}\b|\b[0-9a-f]{48}\b|\b(?:GC|ACC)-[0-9A-F-]{14,24}\b|\b[0-9a-f]{32}\b|(?<![\w-])[\w-]{43}(?![\w-])/g, name('value')).replace(/in \d+s"/g, 'in Ns"').replace(/^\{"version":"[0-9a-z]{8}"\}$/, '{"version":"<the last write>"}');
}
export async function step(name, make, after) {
  const n = ++sent, out = await Promise.all(arms.map((a) => send(a, make(a.saved), n))), d = [];
  const [x, y] = out.map((r, i) => ({ status: r.status, headers: JSON.parse(plain(arms[i], JSON.stringify(r.headers))), body: plain(arms[i], r.body) }));
  if (x.status !== y.status) d.push(`status ts=${x.status} go=${y.status}`);
  for (const h of HEADERS) if (JSON.stringify(x.headers[h]) !== JSON.stringify(y.headers[h])) d.push(`${h} ts=${JSON.stringify(x.headers[h])} go=${JSON.stringify(y.headers[h])}`);
  if (x.body !== y.body) { let i = 0; while (i < x.body.length && x.body[i] === y.body[i]) i++; d.push(`body differs at ${i}\n      ts=${x.body.slice(Math.max(0, i - 80), i + 220)}\n      go=${y.body.slice(Math.max(0, i - 80), i + 220)}`); }
  if (d.length) { bad++; console.log(`DIFF ${n} ${name}\n    ${d.join('\n    ')}`); } else if (process.env.VERBOSE) console.log(`same ${n} ${name} (${x.status}) ${x.body.slice(0, 110)}`);
  out.forEach((r, i) => { let j = {}; try { j = JSON.parse(r.body); } catch { /* not JSON */ } after?.(arms[i].saved, j); });
  return x.status;
}
export const get = (path, o = {}) => () => ({ method: 'GET', path, ...o });
export const post = (path, body, o = {}) => () => ({ method: 'POST', path, body, ...o });
export const want = (status, expected, name) => { if (status !== expected) { bad++; console.log(`UNEXPECTED ${name}: ${status}, the journey needs ${expected}`); } };
export function finish() { console.log(`${sent} requests to each engine, ${bad} mismatches${Object.keys(resets).length ? `; oversized requests cut off and sent again: ${JSON.stringify(resets)}` : ''}`); process.exit(bad ? 1 : 0); }
