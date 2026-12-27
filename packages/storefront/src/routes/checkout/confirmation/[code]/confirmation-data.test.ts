import { describe, expect, it, vi } from 'vitest';
vi.mock('~/utils/seo', () => ({ createSEOHead: vi.fn() }));
import { activeStepFromState, parseLineName, isOrderSettled, isOrderTerminalUnpaid, readOrderUntilSettled, CONFIRMATION_POLL_DELAYS_MS, resolveConfirmationEmail, sleepAbortable, gatewayReturnVerificationError, gatewayReturnProcessing, paymentRefused, paymentUnclear, loadFailure, reverifyUntilSettled, PAYMENT_UNVERIFIED_MESSAGE, PAYMENT_VERIFY_FAILED_MESSAGE, unpaidOrderView } from './confirmation-data';

describe('SellRight confirmation progress', () => {
  it.each([
    ['PendingPayment', 0], ['Paid', 1], ['Shipped', 2], ['PartiallyShipped', 2], ['Delivered', 3],
    ['Cancelled', 0], ['Declined', 0], ['AddingItems', 0], [undefined, 0],
  ])('maps %s to the correct step', (state, step) => {
    expect(activeStepFromState(state as string | undefined)).toBe(step);
  });
});

describe('isOrderSettled', () => {
  it.each([
    ['Paid', true], ['Shipped', true], ['PartiallyShipped', true], ['Delivered', true],
    ['PendingPayment', false], ['Cancelled', false], ['Declined', false], ['AddingItems', false], [undefined, false],
  ])('%s → %s', (state, expected) => {
    expect(isOrderSettled(state as string | undefined)).toBe(expected);
  });
});

describe('isOrderTerminalUnpaid', () => {
  it.each([
    ['Cancelled', true], ['Declined', true],
    ['Paid', false], ['PendingPayment', false], ['Shipped', false], [undefined, false],
  ])('%s → %s', (state, expected) => {
    expect(isOrderTerminalUnpaid(state as string | undefined)).toBe(expected);
  });
});

describe('parseLineName', () => {
  it('splits "<Product> / <Option>" without a stray trailing separator', () => {
    expect(parseLineName('Studio Notebook / Sage')).toEqual({ productName: 'Studio Notebook', variantLabel: 'Sage' });
  });

  it('joins multiple option segments back with " / "', () => {
    expect(parseLineName('Desk Tray / Rose / Large')).toEqual({ productName: 'Desk Tray', variantLabel: 'Rose / Large' });
  });

  it('falls back to the full variant name when there is no separator', () => {
    expect(parseLineName('Stoneware Cup')).toEqual({ productName: 'Stoneware Cup', variantLabel: '' });
  });

  it('prefers the productName snapshot; the variant name becomes the option label', () => {
    expect(parseLineName('Studio Notebook / Sage', 'Studio Notebook')).toEqual({ productName: 'Studio Notebook', variantLabel: 'Sage' });
    expect(parseLineName('Medium - Midnight black', 'Short Sleeve Button-Up Shirt')).toEqual({ productName: 'Short Sleeve Button-Up Shirt', variantLabel: 'Medium · Midnight black' });
  });

  it('falls back to "Product" for an empty variant name', () => {
    expect(parseLineName('')).toEqual({ productName: 'Product', variantLabel: '' });
  });
});

describe('readOrderUntilSettled (abortable receipt poll)', () => {
  const noSleep = async () => {};

  it('returns the first read when the order is already settled', async () => {
    const read = vi.fn(async () => ({ state: 'Paid' }));
    const out = await readOrderUntilSettled(read, new AbortController().signal, { sleep: noSleep });
    expect(out).toEqual({ state: 'Paid' });
    expect(read).toHaveBeenCalledTimes(1);
  });

  it('re-reads while PendingPayment, then returns the settled order', async () => {
    const states = ['PendingPayment', 'PendingPayment', 'Paid'];
    const read = vi.fn(async () => ({ state: states.shift()! }));
    const out = await readOrderUntilSettled(read, new AbortController().signal, { sleep: noSleep });
    expect(out).toEqual({ state: 'Paid' });
    expect(read).toHaveBeenCalledTimes(3);
  });

  it('gives up after the attempt budget and returns the last (still pending) read', async () => {
    const read = vi.fn(async () => ({ state: 'PendingPayment' }));
    const out = await readOrderUntilSettled(read, new AbortController().signal, { attempts: 3, sleep: noSleep });
    expect(out).toEqual({ state: 'PendingPayment' });
    expect(read).toHaveBeenCalledTimes(4); // first read + 3 re-reads
  });

  it('stops polling and resolves null the moment the signal aborts (page unmounted)', async () => {
    const ac = new AbortController();
    const read = vi.fn(async () => ({ state: 'PendingPayment' }));
    const sleep = vi.fn(async () => { ac.abort(); });
    const out = await readOrderUntilSettled(read, ac.signal, { sleep });
    expect(out).toBeNull();
    expect(read).toHaveBeenCalledTimes(1); // no read after the abort
  });

  it('V29: backs off (increasing delays) within the old ~12s window and makes at most 7 reads', async () => {
    const read = vi.fn(async () => ({ state: 'PendingPayment' }));
    const sleep = vi.fn(async (_ms: number, _s: AbortSignal) => {});
    await readOrderUntilSettled(read, new AbortController().signal, { sleep });
    const delays = sleep.mock.calls.map((c) => c[0]);
    expect(delays).toEqual([...CONFIRMATION_POLL_DELAYS_MS]);
    for (let i = 1; i < delays.length; i++) expect(delays[i]).toBeGreaterThan(delays[i - 1]);
    expect(delays.reduce((a, b) => a + b, 0)).toBeLessThanOrEqual(12_500);
    expect(read).toHaveBeenCalledTimes(CONFIRMATION_POLL_DELAYS_MS.length + 1);
    expect(read.mock.calls.length).toBeLessThan(9); // the old fixed schedule's maximum
  });

  it('V29: stops at the first non-pending state (cancelled/declined too), never sleeping after it', async () => {
    for (const terminal of ['Cancelled', 'Declined', 'Paid']) {
      const states = ['PendingPayment', terminal, 'PendingPayment'];
      const read = vi.fn(async () => ({ state: states.shift()! }));
      const sleep = vi.fn(async () => {});
      const out = await readOrderUntilSettled(read, new AbortController().signal, { sleep });
      expect(out).toEqual({ state: terminal });
      expect(read).toHaveBeenCalledTimes(2);
      expect(sleep).toHaveBeenCalledTimes(1);
    }
  });

  it('a fixed delayMs keeps the old fixed schedule', async () => {
    const read = vi.fn(async () => ({ state: 'PendingPayment' }));
    const sleep = vi.fn(async (_ms: number, _s: AbortSignal) => {});
    await readOrderUntilSettled(read, new AbortController().signal, { attempts: 2, delayMs: 1500, sleep });
    expect(sleep.mock.calls.map((c) => c[0])).toEqual([1500, 1500]);
  });

  it('makes no request at all when already aborted, and passes the signal to read', async () => {
    const ac = new AbortController();
    ac.abort();
    const read = vi.fn(async () => ({ state: 'Paid' }));
    expect(await readOrderUntilSettled(read, ac.signal)).toBeNull();
    expect(read).not.toHaveBeenCalled();

    const live = new AbortController();
    const read2 = vi.fn(async (_s: AbortSignal) => ({ state: 'Paid' }));
    await readOrderUntilSettled(read2, live.signal);
    expect(read2).toHaveBeenCalledWith(live.signal);
  });
});

describe('sleepAbortable', () => {
  it('resolves early on abort and leaves no timer behind', async () => {
    vi.useFakeTimers();
    try {
      const ac = new AbortController();
      let resolved = false;
      const p = sleepAbortable(60_000, ac.signal).then(() => { resolved = true; });
      expect(vi.getTimerCount()).toBe(1);
      ac.abort();
      await p;
      expect(resolved).toBe(true);
      expect(vi.getTimerCount()).toBe(0);
    } finally {
      vi.useRealTimers();
    }
  });
  it('resolves after the delay when not aborted', async () => {
    vi.useFakeTimers();
    try {
      const p = sleepAbortable(1500, new AbortController().signal);
      await vi.advanceTimersByTimeAsync(1500);
      await expect(p).resolves.toBeUndefined();
    } finally {
      vi.useRealTimers();
    }
  });
});

describe('resolveConfirmationEmail', () => {
  it('prefers the order contact email (where order mail is sent), then the account email', () => {
    expect(resolveConfirmationEmail({ customerEmail: 'acct@example.net', contactEmail: 'c@example.net' }, 'typed@example.net')).toBe('c@example.net');
    expect(resolveConfirmationEmail({ customerEmail: 'acct@example.net', contactEmail: null }, 'typed@example.net')).toBe('acct@example.net');
  });
  it('a guest order (no customer record) falls back to the order contact email, then the session email', () => {
    expect(resolveConfirmationEmail({ customerEmail: null, contactEmail: 'guest@example.net' }, 'typed@example.net')).toBe('guest@example.net');
    expect(resolveConfirmationEmail({ customerEmail: null }, 'typed@example.net')).toBe('typed@example.net');
  });
  it('is null when nothing names an address', () => {
    expect(resolveConfirmationEmail({ customerEmail: null }, '')).toBeNull();
    expect(resolveConfirmationEmail({}, undefined)).toBeNull();
  });
});

describe('gatewayReturnVerificationError (hosted-gateway return must never read as confirmed)', () => {
  const none = { kind: 'none' } as const;

  it('leaves a normal (non-gateway) confirmation alone, even while PendingPayment', () => {
    expect(gatewayReturnVerificationError(false, none, 'PendingPayment')).toBeNull();
    expect(gatewayReturnVerificationError(false, { kind: 'threw' }, 'PendingPayment')).toBeNull();
  });

  it('shows the error when a gateway return is still PendingPayment after polling and verify gave no pending answer', () => {
    expect(gatewayReturnVerificationError(true, none, 'PendingPayment')).toBe(PAYMENT_UNVERIFIED_MESSAGE);
  });

  it('a verified-pending return (approved, capture not posted yet — DD30367) is processing, not an error', () => {
    expect(gatewayReturnVerificationError(true, { kind: 'verified', status: 'pending' }, 'PendingPayment')).toBeNull();
    expect(gatewayReturnProcessing(true, { kind: 'verified', status: 'pending' }, 'PendingPayment')).toBe(true);
  });

  it('a payment nobody knows the outcome of is neither an error nor approved: the page keeps asking', () => {
    for (const status of ['unknown', 'processing']) {
      const verify = { kind: 'verified', status } as const;
      expect(gatewayReturnVerificationError(true, verify, 'PendingPayment')).toBeNull();
      expect([gatewayReturnProcessing(true, verify, 'PendingPayment'), paymentUnclear(verify)]).toEqual([true, true]);
    }
    expect(paymentUnclear({ kind: 'verified', status: 'pending' })).toBe(false);
  });

  it('once it turns out to have failed the order can be paid again', () => {
    expect(paymentRefused({ kind: 'verified', status: 'failed' }, 'PendingPayment')).toBe(true);
    expect(paymentRefused({ kind: 'verified', status: 'failed' }, 'Paid')).toBe(false);
    expect(paymentRefused({ kind: 'verified', status: 'unknown' }, 'PendingPayment')).toBe(false);
  });

  it('shows the API message for a failed verification, with a default when it has none', () => {
    expect(gatewayReturnVerificationError(true, { kind: 'verified', status: 'failed', message: 'Declined by the provider' }, 'PendingPayment')).toBe('Declined by the provider');
    expect(gatewayReturnVerificationError(true, { kind: 'verified', status: 'failed' }, 'PendingPayment')).toBe(PAYMENT_VERIFY_FAILED_MESSAGE);
  });

  it('shows the unable-to-verify message when the verify call threw and the order is not settled', () => {
    expect(gatewayReturnVerificationError(true, { kind: 'threw' }, 'PendingPayment')).toBe(PAYMENT_UNVERIFIED_MESSAGE);
  });

  it('a settled order wins, whatever verify said (the webhook may have landed first)', () => {
    for (const state of ['Paid', 'Shipped', 'PartiallyShipped', 'Delivered']) {
      expect(gatewayReturnVerificationError(true, { kind: 'threw' }, state)).toBeNull();
      expect(gatewayReturnVerificationError(true, { kind: 'verified', status: 'failed' }, state)).toBeNull();
    }
  });

  it('leaves Cancelled/Declined to their own screen', () => {
    expect(gatewayReturnVerificationError(true, { kind: 'threw' }, 'Cancelled')).toBeNull();
    expect(gatewayReturnVerificationError(true, none, 'Declined')).toBeNull();
  });

  it('a verified-settled gateway return shows the order as usual', () => {
    expect(gatewayReturnVerificationError(true, { kind: 'verified', status: 'settled' }, 'Paid')).toBeNull();
  });
});

describe('gatewayReturnProcessing', () => {
  it('only for a gateway return without a final answer on a PendingPayment order', () => {
    expect(gatewayReturnProcessing(false, { kind: 'verified', status: 'pending' }, 'PendingPayment')).toBe(false);
    expect(gatewayReturnProcessing(true, { kind: 'threw' }, 'PendingPayment')).toBe(false);
    expect(gatewayReturnProcessing(true, { kind: 'verified', status: 'failed' }, 'PendingPayment')).toBe(false);
    expect(gatewayReturnProcessing(true, { kind: 'verified', status: 'pending' }, 'Paid')).toBe(false);
  });
});

describe('reverifyUntilSettled', () => {
  const noSleep = async () => {};
  it('re-verifies each tick and stops once the order settles', async () => {
    const states = ['PendingPayment', 'PendingPayment', 'Paid', 'Paid'];
    const reverify = vi.fn(async () => {});
    const read = vi.fn(async () => ({ state: states.shift()! }));
    const order = await reverifyUntilSettled(reverify, read, new AbortController().signal, { delaysMs: [1, 1, 1, 1, 1], sleep: noSleep });
    expect(order?.state).toBe('Paid');
    expect(reverify).toHaveBeenCalledTimes(3);
  });
  it('keeps going when a re-verify or read throws, and returns the last order when time runs out', async () => {
    let n = 0;
    const reverify = vi.fn(async () => { if (n++ === 0) throw new Error('down'); });
    const read = vi.fn(async () => ({ state: 'PendingPayment' }));
    const order = await reverifyUntilSettled(reverify, read, new AbortController().signal, { delaysMs: [1, 1, 1], sleep: noSleep });
    expect(order?.state).toBe('PendingPayment');
    expect(read).toHaveBeenCalledTimes(3);
  });
  it('stops when the payment turns out to have failed', async () => {
    const answers = ['unknown', 'failed', 'failed'];
    const reverify = vi.fn(async () => ({ status: answers.shift()! }));
    const order = await reverifyUntilSettled(reverify, async () => ({ state: 'PendingPayment' }), new AbortController().signal, { delaysMs: [1, 1, 1], sleep: noSleep });
    expect(order?.state).toBe('PendingPayment');
    expect(reverify).toHaveBeenCalledTimes(2);
  });
  it('returns null once aborted', async () => {
    const ac = new AbortController();
    ac.abort();
    expect(await reverifyUntilSettled(async () => {}, async () => ({ state: 'Paid' }), ac.signal, { delaysMs: [1], sleep: noSleep })).toBeNull();
  });
});

describe('loadFailure', () => {
  it('says "not found" only when the server refused the order', () => {
    for (const status of [400, 401, 403, 404]) expect(loadFailure({ status }).title).toBe('Order not found');
    for (const error of [{ status: 500 }, { status: 429 }, new TypeError('Failed to fetch'), null]) {
      expect(loadFailure(error).title).toBe('We could not load your order');
      expect(loadFailure(error).text).toContain('do not pay again');
    }
  });
});

describe('unpaidOrderView (an unpaid order never reads as confirmed)', () => {
  const unpaid = { state: 'PendingPayment', paymentStatus: 'pending' };
  it('a refused return from a Stripe method, also when the order does not say so yet', () => {
    expect(unpaidOrderView(unpaid, 'failed')).toBe('refused');
  });
  it('a return that is approved or under way, before the order is paid', () => {
    for (const status of ['succeeded', 'pending', 'processing', 'something-new']) expect(unpaidOrderView(unpaid, status)).toBe('processing');
  });
  it('the page opened without parameters says what the order says', () => {
    expect(unpaidOrderView(unpaid, null)).toBe('unpaid');
    expect(unpaidOrderView({ state: 'AddingItems' }, null)).toBe('unpaid');
    expect(unpaidOrderView({ state: 'PendingPayment', paymentStatus: 'authorized' }, null)).toBe('processing');
    expect(unpaidOrderView({ state: 'PendingPayment', paymentStatus: 'failed' }, null)).toBe('refused');
  });
  it('a paid, refunded or ended order wins over any parameter', () => {
    for (const state of ['Paid', 'Shipped', 'PartiallyShipped', 'Delivered', 'PartiallyRefunded', 'Refunded', 'Cancelled', 'Declined'])
      for (const status of [null, 'failed', 'succeeded']) expect(unpaidOrderView({ state, paymentStatus: 'failed' }, status)).toBeNull();
  });
});
