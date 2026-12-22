/** Environments and the settings env.ts refuses in each: one JSON row per environment, `bad` sorted. No database is read. */
import { it } from 'vitest';
import { writeFileSync } from 'node:fs';
import { parseEnv } from '../src/env.js';
import { readFileSync } from 'node:fs';
const VALUES = ['', ' ', '0', '1', ' 1 ', '-1', '1.5', '1e3', '0x10', '17', '999999999999999999', 'abc', 'true', 'false', 'yes', 'test', 'production', 'postgres', 'memory', 'off', 'admin', 'all', 'sandbox', 'a@b.co', 'a@b', ' a@b.co', 'https://shop.example.org', 'http://', 'shop.example.org', 'mailto:x',
  '10.0.0.1', '10.0.0.0/8', '10.0.0.0/33', '2001:db8::/32, 10.1.1.1', '10.0.0.1,', 'fe80::1%eth0', 'usd', 'USDX', 'x-start', 'X-Start ', 'x y', 'k'.repeat(31), 'k'.repeat(32), '600000', '600001', '999', '[]'];
it('writes the rows', () => {
  const names = [...readFileSync(new URL('../src/env.ts', import.meta.url), 'utf8').matchAll(/^  ([A-Z][A-Z0-9_]+): /gm)].map((m) => m[1]!), rows: string[] = [JSON.stringify({ names })];
  const row = (env: Record<string, string>) => {
    let bad: string[] = [];
    try { parseEnv({ DATABASE_URL: 'postgres://u@127.0.0.1/shop', ...env }); }
    catch (e: any) { bad = e.issues ? e.issues.map((i: any) => i.path.join('.')) : [...String(e.message).matchAll(/^(?:- )?([A-Z][A-Z0-9_]+)\b/gm)].map((m) => m[1]!); if (!bad.length) throw e; }
    rows.push(JSON.stringify({ env, bad: [...new Set(bad)].sort() }));
  };
  const skip = new Set(['ADMIN_HANDOFF_CLIENTS', 'ADMIN_HANDOFF_ISSUER', 'HUB_ORIGIN', 'HUB_TARGETS', 'HUB_VAULT_KEYS', 'NODE_ENV']); // parsed by parts that are not ported
  for (const n of names) if (!skip.has(n)) for (const v of VALUES) row({ [n]: v });
  for (const v of ['', 'development', 'test', 'staging']) row({ NODE_ENV: v });
  const live = { NODE_ENV: 'production', STOREFRONT_URL: 'https://shop.example.org' };
  for (const o of [{}, { STOREFRONT_URL: 'https://x.example.com' }, { STOREFRONT_URL: 'https://EXAMPLE.com' }, { DATABASE_URL: 'postgres://u@h/shop_test' }, { DATABASE_URL: 'postgres://u@h/contest' }, { DATABASE_URL: 'postgres://u@h/' }, { DATABASE_URL: 'postgres://u@h/my%2Ddev' }]) row({ ...live, ...o });
  for (const o of [{ SMTP_FROM: 'a@bad.org' }, { FROM_EMAIL: 'a@mail.bad.org' }, { GMAIL_USER: 'a@BAD.org' }, { EMAIL_FROM_BY_APP: 'x=a@bad.org' }, { EMAIL_FROM_BY_APP: 'x=a@bad.org,y=a@good.org' }, { SMTP_FROM: 'a@notbad.org' }]) row({ FORBIDDEN_SENDER_DOMAINS: ' Bad.org , ', ...o });
  writeFileSync(process.env.FUZZ_OUT!, rows.join('\n') + '\n'); console.log(rows.length);
});
