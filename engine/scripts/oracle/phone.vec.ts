/** Records what the phone library makes of numbers as people type them. FUZZ_SEED, FUZZ_N, FUZZ_OUT. */
import { writeFileSync } from 'node:fs';
import { it } from 'vitest';
import { getCountries, getCountryCallingCode, parsePhoneNumberFromString, type CountryCode } from 'libphonenumber-js';
import examples from 'libphonenumber-js/examples.mobile.json';

const N = Number(process.env.FUZZ_N ?? 500);
let state = Number(process.env.FUZZ_SEED ?? 1) >>> 0;
const rnd = (n: number) => { state = (Math.imul(state, 1664525) + 1013904223) >>> 0; return Math.floor((state / 2 ** 32) * n); };
const pick = <T>(xs: readonly T[]): T => xs[rnd(xs.length)]!;

it('phone', () => {
  const countries = getCountries(), out: string[] = [];
  for (let i = 0; i < N; i++) {
    const c = pick(countries), home = rnd(4) ? c : pick([...countries, 'XX' as CountryCode, 'US' as CountryCode]), code = getCountryCallingCode(c);
    let n: string = rnd(3) ? String((examples as Record<string, string>)[c] ?? '2015550123') : Array.from({ length: 3 + rnd(12) }, () => rnd(10)).join('');
    for (let k = rnd(4); k > 0; k--) { const at = rnd(n.length); n = n.slice(0, at) + rnd(10) + n.slice(at + 1); }
    if (rnd(12) === 0) n = n.slice(1); if (rnd(12) === 0) n += rnd(10);
    let text = pick([`+${code}${n}`, `+${code} ${n}`, `${code}${n}`, n, n, `0${n}`, `00${code}${n}`, `011${code}${n}`, `+${code} (0)${n}`, `1${n}`, `8${n}`, `+${rnd(1000)}${n}`]);
    text = text.replace(/(\d{3})(?=\d)/g, (m) => m + pick(['', '', '', ' ', '-', '.', ') ', '/']));
    if (rnd(15) === 0) text += pick([' ext 12', ' x123', '#5', ';ext=99', ', 12', ' - 123#', ' home', 'a', ' доб 3', ';isub=1']);
    if (rnd(20) === 0) text = pick(['tel: ', 'call ', '(', ' ']) + text;
    if (rnd(40) === 0) text = text.replace(/\d/g, (d) => String.fromCharCode(0xff10 + Number(d)));
    if (rnd(60) === 0) text = pick(['', '+', '1', '12', 'none', '+0123456', '9'.repeat(260), '911', '+1']);
    const p = parsePhoneNumberFromString(text, home);
    out.push(JSON.stringify({ text, country: home, want: p?.isValid() ? p.number.slice(1) : '' }));
  }
  writeFileSync(process.env.FUZZ_OUT!, out.join('\n') + '\n');
});
