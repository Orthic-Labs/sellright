/** Renders the messages of internal/delivery/mail with the real templates, for random store themes and texts.
 *  FUZZ_SEED, FUZZ_N, FUZZ_OUT. */
import { writeFileSync } from 'node:fs';
import { it } from 'vitest';
import { adminPasswordReset, orderBalanceDue, orderUpdated, pointsEarned, staffInvite } from '../src/email/templates.js';
import { resolveEmailTheme } from '../src/email/theme.js';
import { resolveFromEmail, resolveStorefrontUrl } from '../src/email/dispatch.js';

const N = Number(process.env.FUZZ_N ?? 500);
let state = Number(process.env.FUZZ_SEED ?? 1) >>> 0;
const rnd = (n: number) => { state = (Math.imul(state, 1664525) + 1013904223) >>> 0; return Math.floor((state / 2 ** 32) * n); };
const pick = <T>(xs: readonly T[]): T => xs[rnd(xs.length)]!;
const T = ['Damned & Co', 'Shop <b>', '"Quoted"', "O'Neil", 'Café', '注文', 'A\nB', '  padded  ', 'x', '🙂 Shop', '&amp;', 'one two three', 'https://a.example/?x=1&y=2'];
const color = () => pick(['#fff', '#A1b2C3', ' #000000 ', 'red', '#12', 5, null, '#gggggg']);
const maybe = <V>(v: () => V, odds = 2): V | undefined => (rnd(odds) ? v() : undefined);
const config = () => ({ ...(rnd(3) ? { emailTheme: { fontFamily: maybe(() => pick(['Georgia, serif', 'x;y', "'A B', c"])), headingFont: maybe(() => pick(['Impact', '<'])), logoUrl: maybe(() => pick(['https://cdn.example/l.png', 'ftp://x', 'https://a b', 'http://x.example/"q"'])),
  footerText: maybe(() => pick(['Foot & Co', 'a\nb', '', 'x'.repeat(130)])), colors: maybe(() => ({ text: color(), muted: color(), footer: color(), rule: color(), button: color(), buttonText: color(), surface: color(), background: color(), card: color(), accent: color() })) } } : {}),
  storefrontUrl: maybe(() => pick(['https://shop.example.com/', ' http://x.example ', 'nope', 'https://ü.example/a//'])), emailFrom: maybe(() => pick(['Shop <a@b.example>', 'a@b.example', ' '])), fromEmail: maybe(() => 'c@d.example') });
const address = () => pick([null, { fullName: pick(T), line1: '1 St', line2: maybe(() => 'Apt 2'), city: 'Austin', province: pick(['TX', '']), postalCode: '78701', country: 'US', phone: maybe(() => '+1 512'), company: maybe(() => pick(T)) }, { city: 'X' }]);
const usable = (a: Record<string, unknown> | null) => (a && (a.line1 || a.city || a.postalCode || a.fullName) ? a : null);
const cents = () => pick([0, 1, 99, 100, 123456, 99999999, rnd(100000)]);

it('mail', () => {
  const out: string[] = [];
  for (let i = 0; i < N; i++) {
    const c = config(), name = pick(T), store = { name, currency: 'USD', config: c }, currency = pick(['USD', 'EUR', 'JPY', 'KWD', 'XYZ', 'usd']);
    const ctx = { name, currency: 'USD', storefrontUrl: resolveStorefrontUrl(store), fromEmail: resolveFromEmail(store), theme: resolveEmailTheme(c) };
    const code = pick(['1001', 'A/B 1', 'ü?']), token = pick(['tok', 'a b/c']), kind = pick(['updated', 'updated', 'due', 'points', 'invite', 'reset'] as const);
    let data: unknown, m: { subject: string; html: string; text: string };
    const pay = `${ctx.storefrontUrl}/orders/${encodeURIComponent(code)}?rt=${encodeURIComponent(token)}&pay=balance`;
    if (kind === 'updated') {
      const ship = address(), bill = address(), lines = Array.from({ length: rnd(4) }, () => ({ name: pick(T), sku: pick(['S-1', 'A&B']), quantity: 1 + rnd(5), unitPrice: cents(), lineTotal: cents(), notice: pick([null, null, 'Ships in May', 'Ships later']) }));
      const d = { placedAt: new Date(Date.UTC(2026, rnd(12), 1 + rnd(28), 23, 59)), email: pick([null, 'a@b.example']), currency, lines, subtotal: cents(), discountTotal: cents(), shippingTotal: cents(), taxTotal: cents(), grandTotal: cents(), couponCodes: pick([[], ['SAVE'], ['A', 'B&C']]), shippingMethod: pick([null, 'Flat & fast']), payment: pick([null, 'Visa ending 4242']) };
      const u = { code, currency, beforeTotal: cents(), afterTotal: cents(), changes: pick([[], ['Added 1 × <x>'], ['a', 'b & c']]), balance: pick([0, 500, -700, cents()]), reason: pick([null, '', 'Because <i>']) };
      const withPay = rnd(2) > 0;
      m = orderUpdated(ctx as never, { ...u, ...(withPay ? { payUrl: pay } : {}), details: { ...d, shippingAddress: usable(ship as never), billingAddress: usable(bill as never) } as never });
      data = { ...u, token: withPay ? token : '', details: { ...d, ship, bill } };
    } else if (kind === 'due') { const amountDue = cents(); m = orderBalanceDue(ctx as never, { code, currency, amountDue, payUrl: pay }); data = { code, currency, amountDue, token }; }
    else if (kind === 'points') { const p = { points: pick([1, 999, 1000, 1234567]), balance: pick([0, 1000, -1234, 98765]), lines: Array.from({ length: rnd(3) }, () => ({ label: pick(T), points: cents() })) }; m = pointsEarned(ctx as never, { ...p, accountUrl: `${ctx.storefrontUrl}/account/rewards` }); data = p; }
    else if (kind === 'invite') { const v = { acceptUrl: 'https://admin.example/accept?t=a&b=1', role: pick(['manager', 'a<b']), inviterEmail: 'boss@example.com' }; m = staffInvite(ctx as never, v); data = v; }
    else { const v = { url: 'https://admin.example/reset?t=a&b=1', ttlMinutes: 30, passkeys: Array.from({ length: rnd(3) }, () => ({ label: pick(T), createdAt: new Date(Date.UTC(2026, rnd(12), 3)) })) }; m = adminPasswordReset(ctx as never, v); data = v; }
    out.push(JSON.stringify({ kind, name, config: c, data, from: ctx.fromEmail, subject: m.subject, html: m.html, text: m.text }));
  }
  writeFileSync(process.env.FUZZ_OUT!, out.join('\n') + '\n');
});
