// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { AuthProvider, useAuth } from './auth';
import { button, click, json, mount, serve } from './test/screen';

const ME = { email: 'o@example.com', stores: [{ storeId: '1', slug: 'main', name: 'Main', currency: 'USD', role: 'owner' }] };
function Who() {
  const { me, unavailable, refresh } = useAuth();
  return <><p>{me?.email ?? 'nobody'} {unavailable ? 'unavailable' : 'answered'}</p><button onClick={() => void refresh()}>again</button></>;
}
beforeEach(() => {
  localStorage.clear(); sessionStorage.clear();
  Object.defineProperty(window, 'location', { value: { ...window.location, pathname: '/', assign: vi.fn() }, writable: true });
});
afterEach(() => vi.unstubAllGlobals());

it('keeps the signed-in person through an outage and lets go of them on a refusal', async () => {
  let answer = () => json(ME);
  serve({ 'GET /me': () => answer() });
  const { container, done } = await mount(<AuthProvider><Who /></AuthProvider>);
  expect(container.textContent).toContain('o@example.com answered');
  answer = () => json({}, 503);
  await click(button(container, 'again'));
  expect(container.textContent).toContain('o@example.com unavailable');
  answer = () => json({}, 401);
  await click(button(container, 'again'));
  expect(container.textContent).toContain('nobody answered');
  done();
});
