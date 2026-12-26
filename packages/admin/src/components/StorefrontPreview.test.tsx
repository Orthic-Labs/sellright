// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MemoryRouter } from 'react-router-dom';
import { button, click, json, link, mount, serve, type Sent } from '../test/screen';

vi.mock('../auth', () => ({ useAuth: () => ({ store: { slug: 'main' } }) }));
const { StorefrontPreview } = await import('./StorefrontPreview');

let sent: Sent[] = [];
async function preview(storefront: unknown, token = () => json({ token: 't', previewUrl: null as string | null })) {
  sent = serve({ 'GET /settings/identity': () => json(storefront === undefined ? {} : { storefront }), 'POST /settings/preview-token': token });
  return mount(<MemoryRouter><StorefrontPreview /></MemoryRouter>);
}
const tokens = () => sent.filter((x) => x.path === '/settings/preview-token').length;
beforeEach(() => { localStorage.clear(); sessionStorage.clear(); });
afterEach(() => vi.unstubAllGlobals());

describe('the storefront preview', () => {
  it.each([
    ['not_configured', 'No storefront is connected'], ['admin_address', 'points at this admin'], ['other_store', 'belongs to another store'],
  ])('without a shop (%s) it explains and makes no link', async (reason, text) => {
    const { container, done } = await preview({ kind: 'none', url: null, reason });
    expect(container.textContent).toContain(text);
    expect(button(container, 'Create a preview link')).toBeUndefined();
    expect(tokens()).toBe(0);
    done();
  });

  it('a server that does not say where the shop is gets no preview', async () => {
    const { container, done } = await preview(undefined);
    expect(container.textContent).toContain('No storefront to preview');
    expect(tokens()).toBe(0);
    done();
  });

  it.each(['external', 'bundled'])('makes a link to an %s shop only when asked', async (kind) => {
    const { container, done } = await preview({ kind, url: 'https://shop.example.com', reason: null }, () => json({ token: 't', previewUrl: 'https://shop.example.com/?preview=t' }));
    expect(tokens()).toBe(0);
    await click(button(container, 'Create a preview link'));
    expect(tokens()).toBe(1);
    expect(link(container, /^Open storefront preview/)!.href).toBe('https://shop.example.com/?preview=t');
    expect(button(container, 'Copy preview link')).toBeDefined();
    done();
  });

  it('never offers a link to another address than the shop', async () => {
    const { container, done } = await preview({ kind: 'external', url: 'https://shop.example.com', reason: null }, () => json({ token: 't', previewUrl: 'https://admin.example.com/?preview=t' }));
    await click(button(container, 'Create a preview link'));
    expect(link(container, /^Open storefront preview/)).toBeUndefined();
    expect(container.textContent).not.toContain('admin.example.com');
    done();
  });

  it('can be tried again after a failure', async () => {
    let ok = false;
    const { container, done } = await preview({ kind: 'external', url: 'https://shop.example.com', reason: null },
      () => (ok ? json({ token: 't', previewUrl: 'https://shop.example.com/?preview=t' }) : json({ error: { code: 'X', message: 'not now' } }, 500)));
    await click(button(container, 'Create a preview link'));
    expect(container.querySelector('[role=alert]')!.textContent).toContain('not now');
    ok = true;
    await click(button(container, 'Try again'));
    expect(link(container, /^Open storefront preview/)).toBeDefined();
    done();
  });
});
