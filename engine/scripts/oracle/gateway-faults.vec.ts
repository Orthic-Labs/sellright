/** Evidence for provider answers the TypeScript client does not survive (reported, not ported). Not a corpus. */
import { afterAll, beforeAll, expect, it, vi } from 'vitest';
import https from 'node:https';
import http from 'node:http';
import { provider } from './gateway-lib.js';
vi.hoisted(() => { process.env.NODE_ENV = 'test'; process.env.DATABASE_URL ??= 'postgres://nobody@127.0.0.1:1/none_test'; process.env.STRIPE_SECRET_KEY_TEST = 'sk_test_synthetic'; process.env.STRIPE_WEBHOOK_SECRET_TEST = 'w'; process.env.STRIPE_PUBLISHABLE_KEY_TEST = 'pk_test_synthetic'; });
vi.mock('../src/db/client.js', async (o) => ({ ...await o<object>(), withStore: (_id: string, f: (tx: unknown) => unknown) => f({}) }));
import { stripeProvider, verifyStripeWebhook } from '../src/payments/stripe.js';
let p: Awaited<ReturnType<typeof provider>>; const real = https.request; const unhandled: string[] = [];
const listeners = process.listeners('unhandledRejection');
beforeAll(async () => { p = await provider(); process.removeAllListeners('unhandledRejection'); process.on('unhandledRejection', (e) => { unhandled.push(String(e)); });
  (https as { request: unknown }).request = (o: http.RequestOptions) => http.request({ host: '127.0.0.1', port: p.port, method: o.method!, headers: o.headers!, path: `/${o.host}${o.path}` }); });
afterAll(() => { p.close(); (https as { request: unknown }).request = real; process.removeAllListeners('unhandledRejection'); listeners.forEach((l) => process.on('unhandledRejection', l as never)); });
it('reports', async () => {
  const pay = { orderCode: 'SR-1', storeId: 's', amount: 1234, currency: 'USD', token: 'pi_1', stripeMode: 'test' as const };
  for (const body of ['"maintenance"', '5', 'true', 'null', '[]', JSON.stringify({ id: 'pi_1', amount: 1234 }), JSON.stringify({ error: true })]) for (const kind of ['pay', 'refund'] as const) {
    unhandled.length = 0;
    const r = await p.run([{ body }], () => Promise.race([kind === 'pay' ? stripeProvider.createPayment(pay) : stripeProvider.refundPayment!({ ...pay, providerRef: 'pi_1', idempotencyKey: 'k' }), new Promise((ok) => setTimeout(() => ok('NEVER SETTLES'), 1500))]));
    console.log('FAULT', kind, body, '=>', JSON.stringify(r.value ?? { threw: r.error }), unhandled.join('; '));
  }
  expect(typeof verifyStripeWebhook).toBe('function');
});
