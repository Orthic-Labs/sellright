// @vitest-environment jsdom
// What the app shows before it knows who is there: the claim screen, the sign-in form, the admin, or "not answering".
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MemoryRouter } from 'react-router-dom';
import { button, click, json, later, link, mount, serve, settle } from './test/screen';

vi.mock('./components/Layout', () => ({ default: () => <p>the admin</p> }));
vi.mock('./components/CommandPalette', () => ({ CommandPalette: () => null }));
vi.mock('./pages/Login', () => ({ default: () => <p>sign-in form</p> }));
const { default: App } = await import('./App');
const { AuthProvider } = await import('./auth');

const ME = { email: 'o@example.com', kind: 'human', auth: 'session', isInstallationAdmin: true, stores: [{ storeId: '1', slug: 'main', name: 'Main', currency: 'USD', role: 'owner' }] };
const down = () => json({ error: { code: 'UNAVAILABLE', message: 'unavailable' } }, 503);
const claimed = () => json({ error: 'not found' }, 404);
const open = async (path = '/') => {
  const s = await mount(<AuthProvider><MemoryRouter initialEntries={[path]}><App /></MemoryRouter></AuthProvider>);
  await vi.dynamicImportSettled(); await settle();
  return s;
};

let assign: ReturnType<typeof vi.fn>;
beforeEach(() => {
  localStorage.clear(); sessionStorage.clear();
  assign = vi.fn();
  Object.defineProperty(window, 'location', { value: { ...window.location, pathname: '/setup', search: '', assign }, writable: true });
});
afterEach(() => vi.unstubAllGlobals());

describe('the installation', () => {
  it('waits for the answer before showing anything', async () => {
    const status = later();
    serve({ 'GET /v1/setup/status': () => status.reply, 'GET /me': () => json({}, 401) });
    const { container, done } = await open();
    expect(container.textContent).toContain('Starting up');
    await status.send(claimed());
    await vi.dynamicImportSettled(); await settle();
    expect(container.textContent).toContain('sign-in form');
    done();
  });

  it('shows the claim screen only when the server says nobody owns it, and keeps the claim link', async () => {
    serve({ 'GET /v1/setup/status': () => json({ claimed: false }), 'GET /me': () => json({}, 401) });
    const { container, done } = await open('/setup?token=t');
    expect(container.querySelector('h1')!.textContent).toBe('Claim your installation');
    expect(assign).not.toHaveBeenCalled();
    done();
  });

  it.each([404, 401, 403])('a refusal (%s) is the normal app', async (status) => {
    serve({ 'GET /v1/setup/status': () => json({ error: 'no' }, status), 'GET /me': () => json({}, 401) });
    const { container, done } = await open();
    expect(container.textContent).toContain('sign-in form');
    done();
  });

  it('says so when the server does not answer, and asks again on request', async () => {
    let up = false;
    serve({ 'GET /v1/setup/status': () => (up ? claimed() : down()), 'GET /me': () => (up ? json(ME) : down()) });
    const { container, done } = await open();
    expect(container.textContent).toContain('The server is not answering');
    expect(container.textContent).not.toContain('sign-in form');
    up = true;
    await click(button(container, 'Try again')); await settle();
    expect(container.textContent).toContain('the admin');
    done();
  });

  it('a claimed installation offers sign-in at the claim address', async () => {
    serve({ 'GET /v1/setup/status': claimed, 'GET /me': () => json({}, 401) });
    const { container, done } = await open('/setup?token=used');
    expect(container.textContent).toContain('already has an owner');
    expect(link(container, 'Sign in')!.getAttribute('href')).toBe('/login');
    done();
  });
});

describe('the session', () => {
  it.each(['/', '/login'])('an outage at %s is not "sign in"', async (path) => {
    let up = false;
    serve({ 'GET /v1/setup/status': claimed, 'GET /me': () => (up ? json({}, 401) : down()) });
    const { container, done } = await open(path);
    expect(container.textContent).toContain('The server is not answering');
    up = true;
    await click(button(container, 'Try again')); await settle();
    expect(container.textContent).toContain('sign-in form');
    done();
  });

  it('a signed-in session is enough when only the installation check fails', async () => {
    serve({ 'GET /v1/setup/status': down, 'GET /me': () => json(ME) });
    const { container, done } = await open();
    expect(container.textContent).toContain('the admin');
    done();
  });
});
