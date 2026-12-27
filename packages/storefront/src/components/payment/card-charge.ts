import { SellRightError } from '~/sellright/client';
import type { GatewayAttempt } from '~/sellright/types/checkout';

/** What one press of PAY with a card came to. */
export type CardCharge =
	/** The money moved. */
	| { kind: 'settled'; attempt: GatewayAttempt }
	/** The card was refused: nothing was charged, another card can be tried. */
	| { kind: 'declined' }
	/** The shop has the payment but cannot say yet whether it went through. It must not be called a refusal, nor be paid again. */
	| { kind: 'checking'; attemptId: string }
	/** No answer reached this page at all. The same request may be sent again: the shop answers a known key without charging twice. */
	| { kind: 'unanswered' }
	/** The request was turned down before any charge. */
	| { kind: 'refused'; message: string };

export const CHARGE_UNANSWERED_MESSAGE = "We couldn't tell whether your payment went through. Check your connection and press the button again: you will not be charged twice.";
export const CHARGE_IN_PROGRESS_MESSAGE = "We're still checking your earlier payment. Please don't pay again; if it goes through, we'll email you.";
export const CARD_DECLINED_MESSAGE = 'The card was declined. Please try a different card.';

/** Messages that say more than "try another card", which would invite a second payment. */
export const isUnresolvedChargeMessage = (message: string): boolean => message === CHARGE_UNANSWERED_MESSAGE || message === CHARGE_IN_PROGRESS_MESSAGE;

/** The codes that say an earlier payment of the order has no answer yet. */
const IN_PROGRESS = ['PAYMENT_IN_PROGRESS', 'RESOLVE_THE_EXISTING_PAYMENT_BEFORE_STARTING_ANOTHER'];

/** Waits before the same request is sent again. With the client's own 8 s limit per request this outlasts the card gateway's 15 s. */
export const CHARGE_REPEAT_DELAYS_MS: readonly number[] = [1000, 2000, 4000];

const wait = (ms: number) => new Promise<void>((resolve) => { setTimeout(resolve, ms); });

/**
 * Sends a charge and, when its answer is lost, asks again with the same request until the shop says what became of it.
 * `repeated`: the request was sent before (an earlier press ended unanswered), so a refusal of this one says nothing about that one.
 */
export async function chargeCard(
	send: () => Promise<GatewayAttempt>,
	opts: { repeated?: boolean; delaysMs?: readonly number[]; sleep?: (ms: number) => Promise<void> } = {},
): Promise<CardCharge> {
	const { delaysMs = CHARGE_REPEAT_DELAYS_MS, sleep = wait } = opts;
	for (let i = 0; ; i++) {
		try {
			const attempt = await send();
			if (attempt.status === 'settled') return { kind: 'settled', attempt };
			if (attempt.status === 'failed') return { kind: 'declined' };
			return { kind: 'checking', attemptId: attempt.attemptId };
		} catch (e) {
			// A clear refusal of the first request: nothing was charged. Anything else may have reached the card gateway.
			if (i === 0 && !opts.repeated && e instanceof SellRightError && e.status >= 400 && e.status < 500) {
				return { kind: 'refused', message: IN_PROGRESS.includes(e.code ?? '') ? CHARGE_IN_PROGRESS_MESSAGE : e.message };
			}
		}
		if (i >= delaysMs.length) return { kind: 'unanswered' };
		await sleep(delaysMs[i]!);
	}
}
