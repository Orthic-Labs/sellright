// @vitest-environment jsdom
import { act } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MemoryRouter } from 'react-router-dom';
import { button, click, description, field, json, later, mount, serve, settle, type, type Sent } from '../test/screen';

const store = { storeId: '1', slug: 'main', name: 'My Store', currency: 'EUR', role: 'owner' };
const refresh = vi.fn(async () => {});
vi.mock('../auth', () => ({ useAuth: () => ({ store, refresh }) }));
const went = vi.fn();
vi.mock('react-router-dom', async (real) => ({ ...await real<object>(), useNavigate: () => went }));
const { default: Onboarding } = await import('./Onboarding');

let sent: Sent[] = [];
type Routes = Parameters<typeof serve>[0];
const cloudflare = { address: 'https://pictures.example.com', managedByServer: false, connection: null };
const usual: Routes = {
  'PATCH /settings/store': () => json({ ok: true }), 'PATCH /settings/selling': () => json({ ok: true }), 'GET /settings/identity': () => json({}),
  'GET /cloudflare/settings': () => json(cloudflare), 'GET /storage/settings': () => json({ config: null }),
};
async function open(routes: Routes = {}) {
  sent = serve({ ...usual, ...routes });
  return mount(<MemoryRouter><Onboarding /></MemoryRouter>);
}
const submit = async (c: HTMLElement) => { await act(async () => { c.querySelector('form')!.requestSubmit(); }); await settle(); };
const patched = () => sent.filter((x) => x.method === 'PATCH').map((x) => [x.path, x.body]);
const pick = (c: HTMLElement, kind: string) => click(c.querySelector(`input[value=${kind}]`));
/** The drawn site beside the form. */
const drawn = (c: HTMLElement) => [...c.querySelectorAll('main > [aria-hidden] svg text')].map((t) => t.textContent);
beforeEach(() => { localStorage.clear(); sessionStorage.clear(); went.mockClear(); });
afterEach(() => vi.unstubAllGlobals());

describe('the first setup', () => {
  it('saves name and currency and goes to the dashboard', async () => {
    const { container, done } = await open();
    expect(field(container, 'Currency').value).toBe('EUR');
    await type(field(container, 'Currency'), 'GBP');
    await submit(container);
    expect(patched()).toEqual([['/settings/store', { name: 'My Store', currency: 'GBP' }]]);
    expect(went).toHaveBeenCalledWith('/', { replace: true });
    done();
  });

  it('a portfolio does not sell at first, and then nothing about money is asked or sent', async () => {
    const { container, done } = await open();
    expect(container.querySelector('input[name=selling]')).toBeNull(); // a shop always sells
    await pick(container, 'portfolio');
    expect(container.querySelector<HTMLInputElement>('input[name=selling]')!.checked).toBe(false);
    expect(container.textContent).not.toContain('Currency');
    await submit(container);
    expect(patched()).toEqual([['/settings/store', { name: 'My Store' }], ['/settings/selling', { portfolio: true, selling: false }]]);
    done();
  });

  it('a portfolio that also sells asks for a currency', async () => {
    const { container, done } = await open();
    await pick(container, 'portfolio');
    await click(container.querySelector('input[name=selling]'));
    expect(field(container, 'Currency').value).toBe('EUR');
    await submit(container);
    expect(patched()).toEqual([['/settings/store', { name: 'My Store', currency: 'EUR' }], ['/settings/selling', { portfolio: true, selling: true }]]);
    done();
  });

  it('the drawing follows the name, the kind and the checkbox', async () => {
    const { container, done } = await open();
    await type(field(container, 'Store name'), 'Harbour Goods');
    expect(drawn(container)).toEqual(expect.arrayContaining(['Harbour Goods', 'Shop all']));
    await pick(container, 'portfolio');
    expect(drawn(container)).toContain('Harbour Goods');
    expect(drawn(container)).not.toContain('Prints');
    await click(container.querySelector('input[name=selling]'));
    expect(drawn(container)).toContain('Prints');
    done();
  });

  it('a missing name and a refused currency are shown at their fields, and the form is kept', async () => {
    const { container, done } = await open({ 'PATCH /settings/store': () => json({ error: { code: 'BAD_REQUEST', message: 'currency must be a two-decimal ISO 4217 code' } }, 400) });
    await type(field(container, 'Store name'), ' ');
    await submit(container);
    expect(patched()).toEqual([]);
    expect(document.activeElement).toBe(field(container, 'Store name'));
    await type(field(container, 'Store name'), 'Blades');
    await submit(container);
    expect(description(field(container, 'Currency'))).toContain('two-decimal');
    expect(document.activeElement).toBe(field(container, 'Currency'));
    expect(field(container, 'Store name').value).toBe('Blades');
    expect(went).not.toHaveBeenCalled();
    done();
  });
});

describe('the optional services', () => {
  const dialog = () => document.querySelector<HTMLElement>('[role=dialog]')!;
  const send = async () => { await act(async () => { dialog().querySelector('form')!.requestSubmit(); }); await settle(); };

  it('Cloudflare is for every site with an address, the bucket for a portfolio', async () => {
    const { container, done } = await open();
    expect([!!button(container, 'Connect Cloudflare'), container.textContent!.includes('Private originals')]).toEqual([true, false]);
    expect(sent.some((x) => x.path === '/storage/settings')).toBe(false);
    await pick(container, 'portfolio');
    await settle();
    expect(button(container, 'Connect Private originals')).toBeDefined();
    done();
    const local = await open({ 'GET /cloudflare/settings': () => json({ ...cloudflare, address: null }) });
    expect(button(local.container, 'Connect Cloudflare')).toBeUndefined();
    expect(local.container.textContent).toContain('once the site has its own address');
    local.done();
  });

  it('a refused key stays in the dialog with the reason; a good one closes it', async () => {
    let good = false;
    const { container, done } = await open({
      'GET /cloudflare/settings': () => json(good ? { ...cloudflare, connection: { zone: 'example.com', proxied: true } } : cloudflare),
      'PUT /cloudflare/settings': () => (good ? json({ connection: {} }) : json({ error: { code: 'BAD_REQUEST', message: 'This key cannot read the zone' } }, 400)),
    });
    await click(button(container, 'Connect Cloudflare'));
    await type(field(dialog(), 'Paste the key'), ' key ');
    await send();
    expect(dialog().querySelector('[role=alert]')!.textContent).toContain('cannot read the zone');
    good = true;
    await send();
    expect(dialog()).toBeNull();
    expect(sent.filter((x) => x.method === 'PUT').map((x) => x.body)).toEqual([{ token: 'key' }, { token: 'key' }]);
    expect(container.textContent).toContain('Connected to example.com');
    expect(patched()).toEqual([]); // the form behind it was not sent
    done();
  });

  it('one Cloudflare key is enough for a bucket; a key for several accounts asks which', async () => {
    let connected = false;
    const answers = [
      json({ error: { code: 'VALIDATION_ERROR', message: 'R2 is not switched on in this Cloudflare account yet' } }, 400),
      json({ connected: false, accounts: [{ id: 'a1', name: 'Mine' }, { id: 'b2', name: 'Work' }] }),
      json({ connected: true, bucket: 'photos', made: true }),
    ];
    const { container, done } = await open({
      'GET /storage/settings': () => json({ config: connected ? { bucket: 'photos', verifiedAt: '2026-01-01T00:00:00.000Z' } : null }),
      'POST /storage/r2': () => { connected = answers.length === 1; return answers.shift()!; },
    });
    await pick(container, 'portfolio');
    await settle();
    await click(button(container, 'Connect Private originals'));
    const page = new URL(dialog().querySelector<HTMLAnchorElement>('a[href^="https://dash.cloudflare.com"]')!.href);
    expect(JSON.parse(page.searchParams.get('permissionGroupKeys')!)).toEqual([{ key: 'workers_r2', type: 'edit' }, { key: 'account_settings', type: 'read' }]);
    expect(field(dialog(), 'Bucket').value).toMatch(/^[a-z0-9][a-z0-9-]*-originals$/);
    await type(field(dialog(), 'Paste the key'), ' key ');
    await type(field(dialog(), 'Bucket'), 'photos');
    await send();
    expect(dialog().querySelector('[role=alert]')!.textContent).toContain('not switched on');
    await send();
    const which = dialog().querySelector('select')!;
    expect([...which.options].map((o) => o.textContent)).toEqual(['Mine', 'Work']);
    await send();
    expect(dialog()).toBeNull();
    expect(container.textContent).toContain('Kept in photos');
    const origin = window.location.origin;
    expect(sent.filter((x) => x.path === '/storage/r2').map((x) => x.body)).toEqual([{ token: 'key', bucket: 'photos', origin }, { token: 'key', bucket: 'photos', origin }, { token: 'key', bucket: 'photos', origin, account: 'a1' }]);
    expect(patched()).toEqual([]);
    done();
  });

  it('a bucket is saved and tested in one step, then the rule for uploads is shown', async () => {
    let working = false;
    const test = later();
    const { container, done } = await open({ 'PUT /storage/settings': () => json({ ok: true }), 'POST /storage/settings/test': () => (working ? test.reply : json({ working: false, error: 'Access denied' })) });
    await pick(container, 'portfolio');
    await settle();
    await click(button(container, 'Connect Private originals'));
    await click(button(dialog(), 'Use Amazon S3, another service, or a key for one bucket'));
    for (const [label, value] of [['Endpoint', 'https://a.example.com'], ['Bucket', 'originals'], ['Access key ID', 'id'], ['Secret access key', 'secret']]) await type(field(dialog(), label!), value!);
    await send();
    expect(dialog().querySelector('[role=alert]')!.textContent).toContain('Access denied');
    working = true;
    await send();
    expect(dialog().textContent).toContain('Testing the bucket');
    await test.send(json({ working: true }));
    expect(dialog().textContent).toContain('AllowedOrigins');
    expect(sent.find((x) => x.method === 'PUT')!.body).toEqual({ endpoint: 'https://a.example.com', region: 'auto', bucket: 'originals', accessKeyId: 'id', secretAccessKey: 'secret' });
    await click(button(dialog(), 'Done'));
    expect(dialog()).toBeNull();
    done();
  });
});
