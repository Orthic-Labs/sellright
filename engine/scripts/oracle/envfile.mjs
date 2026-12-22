/** What dotenv reads from many env files, for internal/config. Usage: envfile.mjs <package.json from which dotenv resolves> <count> > testdata/envfile.json */
import { createRequire } from 'node:module';
const { parse } = createRequire(process.argv[2])('dotenv');
let seed = 20261222; const rnd = (n) => { seed = (Math.imul(seed, 1103515245) + 12345) >>> 0; return (seed >>> 8) % n; }, pick = (a) => a[rnd(a.length)];
const bits = ['A', 'B_1', 'c.d-e', '=', '=', '=', ' ', '\t', '\n', '\n', '\r\n', '\r', "'", '"', '`', '\\', "\\'", '\\"', '\\n', '\\r', '#', 'export ', ': ', ':', '$X', '{"a":[1,"b"]}', 'postgres://u:p@h/d?x=1', '\u00a0', '\ufeff', '\v', '\f', 'é', '😀', 'value'];
const value = () => pick([() => 'plain', () => `"${pick(['a b', 'a\\nb', "it's", 'x#y', '{\\"k\\":1}', 'l1\nl2'])}"`, () => `'${pick(['a b', '{"k":[1,2]}', 'a\\nb', 'x#y'])}'`, () => '`a"b\'c`', () => ' spaced  ', () => 'v # note', () => 'v#note', () => '', () => '$2b$10$abc/def', () => 'a=b=c'])();
const texts = ['', 'A=1', '-----BEGIN KEY-----\nA=1', 'K="-----BEGIN\\nx\\n-----END"\nB=2', "K='a\nb'\nB=2", 'A=1\nA=2'];
for (let i = 0; i < Number(process.argv[3]); i++) texts.push(i % 2
  ? Array.from({ length: 1 + rnd(14) }, () => pick(bits)).join('')
  : Array.from({ length: 1 + rnd(5) }, (_, k) => `${pick(['', '', 'export ', '  '])}${pick(['A', 'B', 'LONG_NAME'])}${k}${pick(['=', '=', ' = ', ': '])}${value()}`).join(pick(['\n', '\r\n', '\n\n', '\n# note\n'])));
console.log(`[${texts.map((Text) => JSON.stringify({ Text, Want: parse(Text) })).join(',\n')}]`);
