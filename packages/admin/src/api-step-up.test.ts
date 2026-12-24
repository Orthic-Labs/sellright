// @vitest-environment jsdom
// Found by the first-run browser flow: a mistyped password in "Confirm it's you" reloaded the app and dropped the dialog.
import { afterEach, expect, it, vi } from 'vitest';
import { api, hub } from './api';

afterEach(() => { vi.unstubAllGlobals(); sessionStorage.clear(); });

it('a refused step-up is told to its dialog; it is not a signed-out session', async () => {
  const assign = vi.fn();
  vi.stubGlobal('location', { ...window.location, pathname: '/', assign });
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ error: { code: 'INVALID_PASSWORD_OR_2FA_CODE', message: 'invalid password or 2FA code' } }), { status: 401 })));
  await expect(api.post('/step-up', { password: 'wrong' })).rejects.toMatchObject({ status: 401, message: 'invalid password or 2FA code' });
  expect(assign).not.toHaveBeenCalled();
  hub.slot = '0b6c3d1e-1111-4222-8333-944455556666';
  await expect(api.post('/step-up', { password: 'wrong' })).rejects.toMatchObject({ status: 401 });
  expect([hub.slot === null, assign.mock.calls.length]).toEqual([false, 0]);
  hub.slot = null;
  await expect(api.get('/orders')).rejects.toMatchObject({ status: 401 });
  expect(assign).toHaveBeenCalledOnce();
});

it('a refused passkey stays in the dialog too, and a session that really ended does not', async () => {
  const assign = vi.fn();
  let code = 'PASSKEY_INVALID';
  vi.stubGlobal('location', { ...window.location, pathname: '/', assign });
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ error: { code, message: 'x' } }), { status: 401 })));
  await expect(api.post('/step-up/passkey/verify', {})).rejects.toMatchObject({ status: 401 });
  expect(assign).not.toHaveBeenCalled();
  code = 'INVALID_OR_EXPIRED_SESSION';
  await expect(api.post('/step-up', { password: 'right' })).rejects.toMatchObject({ status: 401 });
  expect(assign).toHaveBeenCalledOnce();
});
