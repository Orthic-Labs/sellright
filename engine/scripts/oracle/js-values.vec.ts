/** The JavaScript semantics the snapshot hashes rest on: key order, number text, string collation and escaping. */
import { it } from 'vitest';
import { orderEditStoredFingerprint } from '../src/orders/order-edit-stack.js';
import { creditReturnSnapshotDigest } from '../src/account-credit/edit-funding.js';
import { migrationId } from '../src/import/context.js';
import { N, chance, int, pick, rnd, uuid, writer } from './fuzz-lib.js';

const CHARS = [...Array.from({ length: 128 }, (_, i) => String.fromCharCode(i)), 'é', 'É', 'e\u0301', 'ß', 'ü', 'z', 'ñ', 'Ω', 'я', '中', '日', '\u2028', '\u2029', '😀', '\uFFFD', '\uE000', 'ﬁ', 'İ', 'ı'];
const word = () => Array.from({ length: int(0, 6) }, () => pick(chance(0.85) ? CHARS.slice(0, 128) : CHARS)).join('');
const key = () => pick([word, word, () => String(int(0, 120)), () => pick(['01', '4294967294', '4294967295', '-1', '1.5', 'couponCodes', 'CouponCodes', '__a', 'a_b', 'a-b', 'ab'])])();
const num = () => pick([() => int(-1000, 1000), () => rnd() * 10 ** int(-12, 25), () => pick([0, -0, 1e21, 1e-7, 123456789012345680000, 0.000001, 5e-324, 1.7976931348623157e308, 1e15, 1e16, 9007199254740993]), () => rnd()])();
const value = (d: number): any => d > 0 && chance(0.6) ? chance(0.4) ? Array.from({ length: int(0, 4) }, () => value(d - 1)) : Object.fromEntries(Array.from({ length: int(0, 6) }, () => [key(), value(d - 1)])) : pick([num, num, word, () => null, () => chance(0.5)])();
it('writes the corpus', () => {
  const w = writer(), n = N(20000);
  for (let i = 0; i < n; i++) {
    const a = word(), b = chance(0.3) ? pick([a.toUpperCase(), a.toLowerCase(), a + word()]) : word(); w.row('compare', { a, b }, { out: [Math.sign(a.localeCompare(b)), a < b ? -1 : a > b ? 1 : 0] });
    const v = value(3), text = JSON.stringify(v); w.row('digest', text, { out: [JSON.stringify(JSON.parse(text)), orderEditStoredFingerprint(JSON.parse(text)), creditReturnSnapshotDigest(JSON.parse(text))] });
    if (i % 4 === 0) { const s = uuid(), k = word(), id = pick([int(1, 1e9), String(int(1, 1e9))]); w.row('migration', { s, k, id }, { out: migrationId(s, k, 'order', id) }); }
  }
  w.end();
}, 600000);
