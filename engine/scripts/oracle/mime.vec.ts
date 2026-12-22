/** Records what the real mail library puts on the wire: one JSON line per mail, with the message as it leaves the composer.
 *  Random parts are fixed, so the Go composer must produce the same bytes. FUZZ_SEED, FUZZ_N, FUZZ_OUT. */
import { appendFileSync, writeFileSync } from 'node:fs';
import crypto from 'node:crypto';
import { it, vi } from 'vitest';
import nodemailer from 'nodemailer';

const N = Number(process.env.FUZZ_N ?? 500), OUT = process.env.FUZZ_OUT!;
let state = Number(process.env.FUZZ_SEED ?? 1) >>> 0;
const rnd = (n: number) => { state = (Math.imul(state, 1664525) + 1013904223) >>> 0; return Math.floor((state / 2 ** 32) * n); };
const pick = <T>(xs: readonly T[]): T => xs[rnd(xs.length)]!;

const WORDS = ['order', 'Ship,', 'later.', 'café', 'Größe', '注文', '確認', '🙂', '👩‍👩‍👧', 'x=1', '=20', '“quoted”', '"q"', '€12.50', '—', 'a'.repeat(90), 'https://shop.example.com/orders/AB12?rt=' + 'k'.repeat(60), '\t', '  ', '.', '..', 'é'.repeat(40), 'ﬁ', 'naïve', ' ', '&nbsp;', '<b>', '?', '_', 'tab\there', '\u0001', '\ud83d'];
const text = (max: number, breaks: boolean) => { let s = ''; for (let i = rnd(max) + 1; i > 0; i--) s += pick(WORDS) + (breaks && rnd(6) === 0 ? pick(['\n', '\r\n', '\n\n', ' \n', '\r']) : pick([' ', ' ', '', ', '])); return s; };
const NAMES = ['Damned Test', 'Shop & Co', '"Shop, Inc."', 'Café Größe', '注文 ショップ', "O'Neil", 'A.B. Shop', '"Quoted \\"x\\" name"', 'Very long shop name with a lot of ünïcödé characters in it, really', 'Shop 🙂', '" padded "', 'under_score 9'];
const ADDR = ['orders@shop.example.com', 'Info@Shop.Example.COM', 'a.b+c@x-y.example', "o'neil@example.com", 'jõgeva@example.com', 'safe@jõgeva.example', 'jõ@jõgeva.example', 'x@bücher.example', 'x@例え.example', 'a_b=c/d@example.com'];
const from = () => { const a = pick(ADDR); return rnd(3) ? `${pick(NAMES).startsWith('"') ? pick(NAMES.filter((n) => n.startsWith('"'))) : pick(NAMES.filter((n) => !/[",]/.test(n)))} <${a}>` : pick([a, `<${a}>`, ` ${a} `]); };
const ODD = ['Shop, Inc. <x@example.com>', 'a@example.com, b@example.com', 'x@example.com (comment)', 'group: a@example.com;', '"a b"@example.com', 'nobody', '', 'A <a@example.com> B', 'x@[127.0.0.1]', '<<a@example.com>>', 'a@b@example.com', 'Name a@example.com'];

it('mime', async () => {
  writeFileSync(OUT, '');
  vi.spyOn(crypto, 'randomBytes').mockImplementation(((n: number) => Buffer.alloc(n, 0xab)) as never);
  vi.useFakeTimers({ now: Date.parse('2026-12-03T04:05:06.789Z'), toFake: ['Date'] });
  const t = nodemailer.createTransport({ streamTransport: true, buffer: true });
  for (let i = 0; i < N; i++) {
    const big = i % 97 === 0;
    const mail: Record<string, string | undefined> = i < ODD.length ? { to: 'x@example.com', from: ODD[i], subject: 's', text: 't', html: 'h' }
      : { to: rnd(5) ? pick(ADDR) : from(), from: from(), subject: text(12, rnd(9) === 0).slice(0, 300), text: rnd(12) ? text(big ? 6000 : 60, true) : '', html: rnd(8) ? text(big ? 9000 : 120, rnd(3) > 0) : '', ...(rnd(4) ? {} : { replyTo: from() }) };
    let out: unknown;
    try { const r = await t.sendMail(mail as never); out = { raw: (r.message as unknown as Buffer).toString('base64'), envelope: r.envelope, id: r.messageId }; } catch (e) { out = { error: String((e as Error).message) }; }
    appendFileSync(OUT, `${JSON.stringify({ mail, odd: i < ODD.length, out })}\n`);
  }
});
