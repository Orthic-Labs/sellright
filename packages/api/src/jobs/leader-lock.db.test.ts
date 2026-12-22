import { afterAll, expect, it } from 'vitest';
import { closePools, locksPool } from '../db/client.js';
import { env } from '../env.js';
import { retryWhileHeld, withLeaderLock } from './leader-lock.js';

if (!new URL(env.DATABASE_URL).pathname.endsWith('_test')) throw new Error('Leader lock fixture requires a *_test database');
afterAll(async () => {
  await locksPool.query("DELETE FROM scheduler_lease WHERE name IN ('catalog-manifest:fixture-a', 'catalog-manifest:fixture-b', 'auto-deliver')");
  await closePools();
});

it('serializes same-store publishers without suppressing another store', async () => {
  await withLeaderLock('catalog-manifest', async () => {
    expect(await withLeaderLock('catalog-manifest', async () => 'duplicate', 'fixture-a')).toBeUndefined();
    expect(await withLeaderLock('catalog-manifest', async () => 'independent', 'fixture-b')).toBe('independent');
  }, 'fixture-a');
  expect(await withLeaderLock('catalog-manifest', async () => 'released', 'fixture-a')).toBe('released');
});

it('preserves global job locking and releases scoped locks after errors', async () => {
  await withLeaderLock('auto-deliver', async () => {
    expect(await withLeaderLock('auto-deliver', async () => 'duplicate')).toBeUndefined();
  });
  await expect(withLeaderLock('catalog-manifest', async () => { throw new Error('fixture failure'); }, 'fixture-a')).rejects.toThrow('fixture failure');
  expect(await withLeaderLock('catalog-manifest', async () => 'released', 'fixture-a')).toBe('released');
});

it('#498: retryWhileHeld runs the work once the holder is done, and gives up at the limit', async () => {
  const order: string[] = [];
  let release!: () => void;
  const held = new Promise<void>((resolve) => { release = resolve; });
  let started!: () => void;
  const running = new Promise<void>((resolve) => { started = resolve; });
  const holder = withLeaderLock('catalog-manifest', async () => { started(); await held; order.push('holder'); return true; }, 'fixture-a');
  await running;
  expect(await retryWhileHeld(() => withLeaderLock('catalog-manifest', async () => 'never', 'fixture-a'), 0)).toBeUndefined();
  const waiting = retryWhileHeld(() => withLeaderLock('catalog-manifest', async () => { order.push('waiter'); return 'published'; }, 'fixture-a'));
  release();
  await holder;
  expect(await waiting).toBe('published');
  expect(order).toEqual(['holder', 'waiter']);
});
