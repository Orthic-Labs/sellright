import { describe, it, expect } from 'vitest';
import {
  consumeTrialAttempt, consumeLicenseAction, consumeStorekitVerifyFailure,
  cartRetryAfter, recordCartAttempt, consumeCartAttempt, consumeAppsIpAttempt,
} from './apps.limit.js';

// Unique IPs per test so the in-memory, per-process buckets never bleed
// between tests/files (same convention as auth/rate-limit.test.ts).
let n = 0;
const ip = () => `10.0.0.${++n % 250}`;

describe.each([
  ['trial (5/hr per ip+email)', consumeTrialAttempt, 5],
  ['license action (20/15min per ip+licenseKey)', consumeLicenseAction, 20],
  ['storekit verify failure (30/hr per ip+app)', consumeStorekitVerifyFailure, 30],
] as const)('%s', (_name, consume, max) => {
  it('allows the budget, then blocks with a positive retryAfter', async () => {
    const theIp = ip();
    for (let i = 0; i < max; i++) expect(await consume(theIp, 'Used@up.com')).toBe(0);
    expect(await consume(theIp, 'used@up.com')).toBeGreaterThan(0);
  });

  it('is keyed per (ip, identifier)', async () => {
    const theIp = ip();
    for (let i = 0; i <= max; i++) await consume(theIp, 'a');
    expect(await consume(theIp, 'b')).toBe(0);
    expect(await consume(ip(), 'a')).toBe(0);
  });

  it('admits exactly the budget when requests arrive together (#503)', async () => {
    const theIp = ip();
    const waits = await Promise.all(Array.from({ length: max + 10 }, () => consume(theIp, 'burst')));
    expect(waits.filter((w) => w === 0)).toHaveLength(max);
  });
});

describe('cart rate limit (60/min per ip)', () => {
  it('allows up to 60 attempts then blocks', async () => {
    const theIp = ip();
    for (let i = 0; i < 60; i++) {
      expect(await cartRetryAfter(theIp)).toBe(0);
      await recordCartAttempt(theIp);
    }
    expect(await cartRetryAfter(theIp)).toBeGreaterThan(0);
  });

  it('is per-ip — a different ip is unaffected', async () => {
    const theIp = ip();
    for (let i = 0; i < 60; i++) await recordCartAttempt(theIp);
    expect(await cartRetryAfter(theIp)).toBeGreaterThan(0);
    expect(await cartRetryAfter(ip())).toBe(0);
  });
});


describe('atomic public cart budget', () => {
  it('admits exactly 60 concurrent requests per tenant and trusted IP', async () => {
    const theIp = ip();
    const attempts = await Promise.all(Array.from({ length: 80 }, () => consumeCartAttempt('atomic-cart-tenant', theIp)));
    expect(attempts.filter(retry => retry === 0)).toHaveLength(60);
    expect(attempts.filter(retry => retry > 0)).toHaveLength(20);
    expect(await consumeCartAttempt('another-cart-tenant', theIp)).toBe(0);
    expect(await consumeCartAttempt('atomic-cart-tenant', ip())).toBe(0);
    expect(await consumeCartAttempt('atomic-cart-tenant', theIp)).toBeGreaterThan(0);
  });
});

describe('apps per-IP budget (60/min per ip and route, independent of the licence key)', () => {
  it('allows 60 attempts then blocks that route for the ip', async () => {
    const theIp = ip();
    for (let i = 0; i < 60; i++) expect(await consumeAppsIpAttempt('downloads', theIp)).toBe(0);
    expect(await consumeAppsIpAttempt('downloads', theIp)).toBeGreaterThan(0);
  });

  it('is keyed per route and per ip', async () => {
    const theIp = ip();
    for (let i = 0; i < 60; i++) await consumeAppsIpAttempt('activate', theIp);
    expect(await consumeAppsIpAttempt('activate', theIp)).toBeGreaterThan(0);
    expect(await consumeAppsIpAttempt('updates', theIp)).toBe(0);
    expect(await consumeAppsIpAttempt('activate', ip())).toBe(0);
  });
});
