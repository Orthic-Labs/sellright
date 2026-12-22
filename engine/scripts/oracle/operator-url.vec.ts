/** Corpus for the URL rules of `bootstrap`: new URL(...).hostname as bootstrap.ts reads BOOTSTRAP_STORE_HOSTNAMES, and
 *  the real normalizeStorefrontUrl. Output: phase0/operator-url.json. */
import { it } from 'vitest';
import { writeFileSync } from 'node:fs';
import { normalizeStorefrontUrl } from '../src/lib/storefront-url.js';

let seed = Number(process.env.FUZZ_SEED ?? 1);
const rnd = () => { seed |= 0; seed = seed + 0x6D2B79F5 | 0; let t = Math.imul(seed ^ seed >>> 15, 1 | seed); t = t + Math.imul(t ^ t >>> 7, 61 | t) ^ t; return ((t ^ t >>> 14) >>> 0) / 4294967296; };
const pick = <T>(xs: readonly T[]): T => xs[Math.floor(rnd() * xs.length)]!;

const SCHEMES = ['', '', 'https://', 'http://', 'HTTPS://', 'ftp://', 'custom://', 'https:', 'https:\\\\', '://'];
const USERS = ['', '', '', '', 'user@', 'u:p@', '@'];
const HOSTS = ['shop.example.test', 'Shop.Example.TEST.', 'b\u00fccher.test', 'xn--bcher-kva.test', 'localhost', '127.0.0.1', '127.1', '0x7f.0.0.1', '017700000001', '999.1.1.1',
  '1.2.3.4.5', 'a.09', '[::1]', '[2001:DB8::0001]', '[::ffff:1.2.3.4]', '[bad]', 'bad host', 'a%41.test', 'a%2fb.test', 'under_score.test', '-x.test', 'a..b', '.', '', 'x|y', 'a<b', '%', 'ｓｈｏｐ.test',
  'a!b.test', 'a\'b.test', 'a"b.test', 'a~b.test', '{x}.test', 'a,b', '1.2.3.4', '1.2.3.4.', 'a.1b', '１.２.３.４'];
const PORTS = ['', '', '', ':443', ':80', ':8443', ':', ':0', ':65536', ':abc', ':00443'];
const TAILS = ['', '', '/', '/store/', '/a/../b', '/a/./b/', '?q=1', '#f', '/x y', '\\win',
  '//b', '/a//b', '/%2e%2e/x', '/a/%2E', '/a/..', '/é', '/{x}^`|[]"<>', '?', '#', '?#', '/p?', '/a%2fb', '/..//a/'];

it('writes the corpus', () => {
  const rows = [];
  for (let i = 0; i < 1500; i++) {
    const input = pick(['', '', ' ']) + pick(SCHEMES) + pick(USERS) + pick(HOSTS) + pick(PORTS) + pick(TAILS);
    let hostname: string | null = null;
    try { hostname = new URL(input.trim().includes('://') ? input.trim() : `https://${input.trim()}`).hostname; } catch { hostname = null; }
    rows.push({ input, hostname, storefront: normalizeStorefrontUrl(input) });
  }
  writeFileSync('phase0/operator-url.json', JSON.stringify(rows));
});
