// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { attempts, outcomeUnknown } from './attempt';
import { ApiError } from './api-error';
import { api, auth } from '../api';
import { parseRate } from '../pages/page-parsers';

describe('a change sent again', () => {
  it('keeps its key until it was made or is another one', () => {
    const a = attempts();
    const first = a.key({ points: 500 });
    expect(a.key({ points: 500 })).toBe(first);
    expect(a.key({ points: 400 })).not.toBe(first);
    const again = a.key({ points: 500 });
    a.done();
    expect(a.key({ points: 500 })).not.toBe(again);
  });
  it('knows when an answer says nothing about the change', () => {
    expect([0, 408, 500, 502, 504].map((s) => outcomeUnknown(new ApiError(s, 'x')))).toEqual([true, true, true, true, true]);
    expect([400, 401, 403, 404, 409, 422, 429].some((s) => outcomeUnknown(new ApiError(s, 'x')))).toBe(false);
  });
});

it('reads a rate only when it is a plain number', () => {
  expect([parseRate('1.0834'), parseRate('0.92'), parseRate('155')]).toEqual([10834, 9200, 1550000]);
  for (const bad of ['1,08', '', '0', '-1', '1e2', '1.08345', 'abc']) expect(parseRate(bad), bad).toBeNull();
});

describe('the store of a tab', () => {
  beforeEach(() => { localStorage.clear(); sessionStorage.clear(); });
  afterEach(() => { vi.unstubAllGlobals(); localStorage.clear(); sessionStorage.clear(); });
  it('stays when another tab switches stores', async () => {
    const seen: (string | undefined)[] = [];
    vi.stubGlobal('fetch', async (_u: string, init: RequestInit) => { seen.push((init.headers as Record<string, string>)['x-store-slug']); return new Response('{}'); });
    auth.store = 'one';
    localStorage.setItem('sr_admin_store', 'two'); // what another tab does
    await api.post('/gift-cards', {});
    expect(seen).toEqual(['one']);
    sessionStorage.clear(); // a new tab starts where the last switch went
    expect(auth.store).toBe('two');
    auth.store = null;
    expect([auth.store, localStorage.getItem('sr_admin_store')]).toEqual([null, null]);
  });
});
