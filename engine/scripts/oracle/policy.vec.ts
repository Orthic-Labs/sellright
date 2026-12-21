/** Differential scenarios for internal/policy: every host entry point under every scripted answer of two policies. */
import { it } from 'vitest';
import { writeFileSync } from 'node:fs';
import { closePools } from '../src/db/client.js';
import { chance, done, pick, play, q, registerPolicies, reseed, type Scenario } from './settlement-lib.js';

const base = Number(process.env.FUZZ_SEED ?? 1);
it('writes the scenarios', async () => {
  registerPolicies(); reseed(base);
  const answers: Record<string, (string | undefined)[]> = { attempt: [undefined, 'veto', 'throw', 'sql', 'reserve', 'reserve_same'], capture: [undefined, 'cancel', 'throw'], shape: [undefined, 'override', 'throw', 'sql'], replay: [undefined, 'false', 'refuse', 'full'],
    checkout: [undefined, 'veto', 'refusal', 'both', 'metadata', 'engine_key', 'same_key', 'replace', 'negative', 'zero_adjustment', 'blank_label', 'throw'], fingerprint: [undefined, 'abc'] };
  const cases: { hook: string; hooks: any; state?: string; quarantine?: boolean }[] = [];
  for (const [hook, how] of Object.entries(answers)) for (const a of how) for (const b of how) cases.push({ hook, hooks: { alpha: { [hook]: a }, beta: { [hook]: b } } });
  for (const hook of ['attempt', 'capture']) cases.push({ hook, hooks: {}, quarantine: true });
  for (const state of ['Cancelled', 'Paid']) cases.push({ hook: 'attempt', hooks: { alpha: { attempt: 'reserve' } }, state });
  cases.push({ hook: 'extensions', hooks: {} }, { hook: 'eligibility', hooks: {} });
  const out: string[] = [];
  for (const [i, c] of cases.entries()) {
    const hex = (base * 1e6 + 5e5 + i).toString(16).padStart(12, '0'), store = `aaaaaaaa-0000-4000-8000-${hex}`, orderId = `bbbbbbbb-0000-4000-8000-${hex}`;
    const metadata = { hooks: c.hooks, ...(c.quarantine ? { vendure: { financialReconciliationV1: 1 } } : {}) };
    const s: Scenario = { name: `${c.hook} ${JSON.stringify(c.hooks)} ${c.state ?? ''}${c.quarantine ? ' quarantined' : ''}`, store, seed: [`INSERT INTO store (id, slug, name, currency, config) VALUES (${q(store)}, 'pol-${hex}', 'P', 'USD', '{}')`,
      `INSERT INTO "order" (id, store_id, code, state, metadata, grand_total) VALUES (${q(orderId)}, ${q(store)}, 'P-1', ${q(c.state ?? 'PendingPayment')}, ${q(metadata)}, 100)`], ops: [] };
    const x = pick([{ source: 's' }, undefined]) && chance(0.5) ? { alpha: { source: 's', dropped: 1 } } : null;
    switch (c.hook) {
      case 'attempt': s.ops = [{ op: 'attempt', orderId, provider: pick(['nmi', 'stripe', 'sezzle']), purpose: pick(['checkout', 'balance']) }, { op: 'attempt', orderId, provider: 'stripe', purpose: 'checkout' }, { op: 'placement', orderId, provider: pick(['manual', 'gift_card', 'zero_total']) }]; break;
      case 'capture': case 'shape': s.ops = [{ op: c.hook, orderId }]; break;
      case 'replay': case 'fingerprint': s.ops = ['idempotency_key', 'converted_cart', 'unique_violation'].map((origin) => ({ op: 'replay', orderId, origin })); break;
      case 'checkout': s.ops = [{ op: 'checkout', orderId, raw: x }]; break;
      case 'extensions': s.ops = [null, {}, { alpha: { source: 'a', b: 1 } }, { alpha: {} }, { alpha: null }, { beta: {} }, { zed: 1, beta: {} }, { alpha: { source: 'a' }, nope: 1 }].map((raw) => ({ op: 'extensions', raw })); break;
      case 'eligibility': s.ops = [undefined, 'refuse-alpha', 'refuse-beta', 'badrefuse-beta', 'throw-alpha'].flatMap((coupon) => [null, { alpha: { source: 'z' } }].map((raw) => ({ op: 'eligibility', orderId, coupon, raw }))); break;
    }
    out.push(await play(s));
  }
  writeFileSync(process.env.FUZZ_OUT!, out.join('\n') + '\n'); console.log(`rows ${out.length}`);
  await done(); await closePools();
}, 600000);
