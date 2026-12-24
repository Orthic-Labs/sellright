// @vitest-environment jsdom
import { act } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MemoryRouter } from 'react-router-dom';
import { description, field, json, later, mount, serve, settle, type } from '../test/screen';

vi.mock('../auth', () => ({ useAuth: () => ({ me: null }) }));
const { default: Setup } = await import('./Setup');

let assign: ReturnType<typeof vi.fn>;
beforeEach(() => { assign = vi.fn(); Object.defineProperty(window, 'location', { value: { ...window.location, assign }, writable: true }); localStorage.clear(); });
afterEach(() => vi.unstubAllGlobals());

const open = (path = '/setup?token=tok') => mount(<MemoryRouter initialEntries={[path]}><Setup /></MemoryRouter>);
const GOOD = { 'Your name': 'Ada Owner', Email: 'ada@example.com', Password: 'a long passphrase', 'Confirm password': 'a long passphrase' };
async function fill(c: HTMLElement, values: Partial<typeof GOOD> = GOOD) {
  for (const [label, value] of Object.entries(values)) await type(field(c, label), value);
}
const submit = async (c: HTMLElement) => { await act(async () => { c.querySelector('form')!.requestSubmit(); }); await settle(); };

describe('claiming an installation', () => {
  it('names every field for people, password managers and autofill', async () => {
    const { container, done } = await open();
    expect(Object.keys(GOOD).map((l) => [field(container, l).name, field(container, l).autocomplete])).toEqual([
      ['name', 'name'], ['email', 'email'], ['new-password', 'new-password'], ['confirm-password', 'new-password']]);
    done();
  });

  it('describes each problem at its field and moves to the first one', async () => {
    const sent = serve({});
    const { container, done } = await open();
    await fill(container, { 'Your name': 'Ada', Email: 'ada', Password: 'short', 'Confirm password': 'other' });
    await submit(container);
    expect(sent).toEqual([]);
    expect(document.activeElement).toBe(field(container, 'Email'));
    expect(field(container, 'Your name').getAttribute('aria-invalid')).toBeNull();
    expect(description(field(container, 'Email'))).toContain('full email address');
    expect(description(field(container, 'Password'))).toContain('at least 12');
    expect(description(field(container, 'Confirm password'))).toContain('do not match');
    done();
  });

  it('a refused field keeps the form and points at the field', async () => {
    serve({ 'POST /v1/setup/claim': () => json({ error: { code: 'BAD_REQUEST', message: 'invalid email', param: 'email' } }, 400) });
    const { container, done } = await open();
    await fill(container);
    await submit(container);
    expect(description(field(container, 'Email'))).toBe('Invalid email');
    expect(document.activeElement).toBe(field(container, 'Email'));
    expect(field(container, 'Password').value).toBe(GOOD.Password);
    expect(assign).not.toHaveBeenCalled();
    done();
  });

  it.each([
    ['a structured refusal', () => json({ error: { code: 'BAD_REQUEST', message: 'the request was refused' } }, 400), 'The request was refused'],
    ['an older text refusal', () => json({ error: 'password too common' }, 400), 'Password too common'],
    ['a proxy page', () => new Response('<html>502</html>', { status: 502 }), 'The server is unavailable'],
    ['a limit with a wait', () => json({ error: { code: 'RATE_LIMITED', message: 'too many' } }, 429, { 'retry-after': '40' }), 'Try again in 40 seconds'],
    ['a limit that says it itself', () => json({ error: { code: 'RATE_LIMITED', message: 'too many attempts — try again in 12s' } }, 429), 'try again in 12s'],
    ['a used link', () => json({ error: 'not found' }, 404), 'sellright setup-link'],
  ])('%s is announced and nothing typed is lost', async (_name, answer, text) => {
    serve({ 'POST /v1/setup/claim': answer });
    const { container, done } = await open();
    await fill(container);
    await submit(container);
    const alert = container.querySelector('[role=alert]')!;
    expect(alert.textContent).toContain(text);
    expect(document.activeElement!.contains(alert)).toBe(true);
    for (const [label, value] of Object.entries(GOOD)) expect(field(container, label).value).toBe(value);
    done();
  });

  it('says it is working, sends once, and hands over to onboarding', async () => {
    const answer = later();
    const sent = serve({ 'POST /v1/setup/claim': () => answer.reply });
    const { container, done } = await open();
    await fill(container, { ...GOOD, 'Your name': '  Ada Owner ' });
    await submit(container);
    await submit(container);
    expect(container.querySelector('[role=status]')!.textContent).toBe('Creating your account');
    expect(sent).toEqual([{ method: 'POST', path: '/v1/setup/claim', body: { token: 'tok', name: 'Ada Owner', email: 'ada@example.com', password: GOOD.Password } }]);
    await answer.send(json({ storeSlug: 'main' }));
    expect(assign).toHaveBeenCalledWith('/onboarding');
    done();
  });

  it('without a link it says how to get one', async () => {
    const { container, done } = await open('/');
    expect(container.textContent).toContain('sellright setup-link');
    expect(container.querySelector('form')).toBeNull();
    done();
  });
});
