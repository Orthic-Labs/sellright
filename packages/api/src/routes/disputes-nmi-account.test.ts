import { describe, expect, it, vi } from 'vitest';
import { createHmac } from 'node:crypto';

vi.mock('../payments/gateway-account.js', async (orig) => {
  const actual = await orig<typeof import('../payments/gateway-account.js')>();
  return { ...actual,
  resolveGatewayAccount: async (_s: string, _m: string, accountId: string, mode?: string) => {
    if (accountId === 'unknown') throw new actual.GatewayNotConfiguredError('not configured');
    if (accountId === 'outage' || (accountId === 'half-outage' && mode === 'live')) throw new Error('connection terminated');
    if (accountId === 'db' && !mode) throw new Error('mode is required');
    if (accountId === 'db' && mode === 'live') throw new actual.GatewayNotConfiguredError('not configured');
    return { accountId, storeId: _s, method: 'nmi', mode, securityKey: 's',
      privateKey: accountId === 'ambiguous' || mode === 'test' ? 'test-signing' : 'live-signing' };
  },
  };
});
import { disputeRoutes } from './disputes.js';

const storeId = '11111111-1111-4111-8111-111111111111';
const sign = (body: string, key: string) => {
  const t = Math.floor(Date.now() / 1000); // the signature timestamp must be fresh (5 minute tolerance)
  return `t=${t},s=${createHmac('sha256', key).update(`${t}.${body}`).digest('hex')}`;
};
const post = (accountId: string, body: string, sig: string) => disputeRoutes.request(`/v1/webhooks/nmi/${storeId}/${accountId}`, {
  method: 'POST', body, headers: { 'content-type': 'application/json', 'webhook-signature': sig },
});

describe('NMI chargeback webhook — DB-backed account', () => {
  const body = JSON.stringify({ event_id: 'e', event_type: 'transaction.sale.success' });
  it('resolves the per-mode DB account by signature instead of 404ing', async () => {
    expect((await post('db', body, sign(body, 'test-signing'))).status).toBe(200);
  });
  it('rejects a signature no configured mode verifies', async () => {
    expect((await post('db', body, sign(body, 'wrong'))).status).toBe(401);
  });
  it('rejects zero configured identities before any database work', async () => {
    expect((await post('unknown', body, sign(body, 'test-signing'))).status).toBe(401);
  });
  it('#489: an outage while reading the account asks NMI to retry, never 401', async () => {
    expect((await post('outage', body, sign(body, 'live-signing'))).status).toBe(503);
    // Only the live keys could not be read: a live-signed event may be genuine, a test-signed one is verified.
    expect((await post('half-outage', body, sign(body, 'live-signing'))).status).toBe(503);
    expect((await post('half-outage', body, sign(body, 'test-signing'))).status).toBe(200);
  });
  it.each(['live', 'test'])('resolves named account %s mode by signature', async mode => {
    expect((await post('named', body, sign(body, `${mode}-signing`))).status).toBe(200);
  });
  it('rejects two verifying mode identities before any database work', async () => {
    const chargeback = JSON.stringify({ event_type: 'chargeback.batch.complete', event_body: { chargebacks: [{ id: 'x' }] } });
    expect((await post('ambiguous', chargeback, sign(chargeback, 'test-signing'))).status).toBe(401);
  });
});
