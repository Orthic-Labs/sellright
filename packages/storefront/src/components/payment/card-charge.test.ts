import { describe, expect, it, vi } from 'vitest';
import { CHARGE_IN_PROGRESS_MESSAGE, chargeCard } from './card-charge';
import { SellRightError } from '~/sellright/client';
import type { GatewayAttempt } from '~/sellright/types/checkout';

const answer = (status: string) => ({ attemptId: 'a1', status }) as GatewayAttempt;
const refusal = (status: number, code: string) => new SellRightError(status, { error: { code, message: 'the shop said no' } } as never);
const quick = { delaysMs: [1, 1], sleep: async () => {} };

describe('what a card payment came to', () => {
	it('names a settled and a refused charge', async () => {
		expect(await chargeCard(async () => answer('settled'), quick)).toEqual({ kind: 'settled', attempt: answer('settled') });
		expect(await chargeCard(async () => answer('failed'), quick)).toEqual({ kind: 'declined' });
	});
	it('never calls a charge without a clear result a refusal', async () => {
		for (const status of ['unknown', 'pending', 'processing']) {
			expect(await chargeCard(async () => answer(status), quick), status).toEqual({ kind: 'checking', attemptId: 'a1' });
		}
	});
	it('asks again when the answer is lost, and takes the one that comes', async () => {
		const send = vi.fn().mockRejectedValueOnce(new DOMException('timed out', 'TimeoutError')).mockRejectedValueOnce(refusal(502, 'BAD_GATEWAY')).mockResolvedValueOnce(answer('settled'));
		expect((await chargeCard(send, quick)).kind).toBe('settled');
		expect(send).toHaveBeenCalledTimes(3);
	});
	it('says so when no answer ever comes', async () => {
		const send = vi.fn().mockRejectedValue(new TypeError('Failed to fetch'));
		expect(await chargeCard(send, quick)).toEqual({ kind: 'unanswered' });
		expect(send).toHaveBeenCalledTimes(3);
	});
	it('a refusal of the first request means nothing was charged; of a repeated one it means nothing', async () => {
		const send = vi.fn().mockRejectedValue(refusal(409, 'ORDER_IS_NOT_PAYABLE'));
		expect(await chargeCard(send, quick)).toEqual({ kind: 'refused', message: 'the shop said no' });
		expect(send).toHaveBeenCalledTimes(1);
		expect(await chargeCard(send, { ...quick, repeated: true })).toEqual({ kind: 'unanswered' });
	});
	it('an earlier payment that is still being checked is said, not "try another card"', async () => {
		for (const code of ['PAYMENT_IN_PROGRESS', 'RESOLVE_THE_EXISTING_PAYMENT_BEFORE_STARTING_ANOTHER']) {
			expect(await chargeCard(async () => { throw refusal(409, code); }, quick)).toEqual({ kind: 'refused', message: CHARGE_IN_PROGRESS_MESSAGE });
		}
	});
});
