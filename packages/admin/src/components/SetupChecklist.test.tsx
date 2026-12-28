// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MemoryRouter } from 'react-router-dom';
import { button, click, json, link, mount, serve } from '../test/screen';

let admin = true;
const refresh = vi.fn(async () => {});
vi.mock('../auth', () => ({ useAuth: () => ({ me: { isInstallationAdmin: admin }, store: { slug: 'main' }, refresh }) }));
const success = vi.fn(), failure = vi.fn();
vi.mock('./Toast', () => ({ useToast: () => ({ success, error: failure }) }));
const { default: SetupChecklist } = await import('./SetupChecklist');

const line = (requirement: string, state: string, ok: boolean, detail: string) => ({ ok, detail, requirement, state, blocksPublish: requirement === 'required' && !ok, checkedAt: null });
const LIST = {
  products: line('recommended', 'missing', false, 'The active products are sold out or have no enabled variant'),
  domain: line('manual', 'configured', true, 'Address set. SellRight does not check DNS or HTTPS'),
  payments: line('required', 'missing', false, 'No live payment method has passed its connection test yet'),
  email: { ...line('required', 'verified', true, 'A test email was delivered'), checkedAt: '2026-01-02T03:04:05.000Z' },
  shipping: line('not_applicable', 'configured', true, 'Every product is digital'),
  tax: line('recommended', 'configured', true, 'One country rate is set'),
  recoveryKit: line('required', 'configured', true, 'Downloaded'),
  offSiteBackup: line('manual', 'missing', false, 'Not yet confirmed'),
  shippingAndTax: { ok: true, detail: 'both' },
};
const open = () => mount(<MemoryRouter><SetupChecklist /></MemoryRouter>);
const group = (c: HTMLElement, title: string) => [...c.querySelectorAll('h3')].find((h) => h.textContent === title)?.parentElement as HTMLElement;
const rows = (c: HTMLElement, title: string) => [...(group(c, title)?.querySelectorAll('li') ?? [])].map((li) => li.textContent!);

beforeEach(() => { admin = true; localStorage.clear(); sessionStorage.clear(); refresh.mockClear(); success.mockClear(); failure.mockClear(); });
afterEach(() => vi.unstubAllGlobals());

describe('what the checklist says', () => {
  it('sorts the lines by what they mean, and tells proven from merely set', async () => {
    serve({ 'GET /system/checklist': () => json(LIST) });
    const { container, done } = await open();
    expect(container.textContent).toContain('2 of 3 required checks done');
    expect(rows(container, 'Required to publish').map((r) => r.slice(0, 20))).toEqual([expect.stringContaining('PaymentsTo do'), expect.stringContaining('EmailVerified'), expect.stringContaining('Recovery kitSet up')]);
    expect(rows(container, 'Recommended')).toHaveLength(2);
    expect(rows(container, 'For you to check')[0]).toContain('Set, not checked');
    expect(rows(container, 'Not needed for this store')).toEqual([expect.stringContaining('ShippingNot needed')]);
    expect(container.textContent).not.toContain('Shipping and tax');
    done();
  });

  it('every action is a link that names where it goes', async () => {
    serve({ 'GET /system/checklist': () => json(LIST) });
    const { container, done } = await open();
    expect(Object.fromEntries([...container.querySelectorAll('a')].map((a) => [a.textContent!.trim(), a.getAttribute('href')]))).toEqual({
      'Open payments': '/settings/payments', 'Open email settings': '/settings/email', 'Open products': '/products',
      'Open shipping methods': '/settings/shipping', 'Open taxes': '/tax-zones', 'Open store profile': '/settings',
    });
    done();
  });

  it('something this account cannot see is not "to do"', async () => {
    admin = false;
    serve({ 'GET /system/checklist': () => json({ ...LIST, recoveryKit: line('required', 'unavailable', false, 'An installation administrator downloads it') }) });
    const { container, done } = await open();
    expect(rows(container, 'Required to publish')[2]).toContain('Can’t be checked');
    expect(button(container, /Download/)).toBeUndefined();
    done();
  });

  it('reads the checklist of an older server', async () => {
    const old = Object.fromEntries(['products', 'domain', 'payments', 'email', 'shippingAndTax', 'recoveryKit', 'offSiteBackup'].map((k) => [k, { ok: k === 'email', detail: k }]));
    serve({ 'GET /system/checklist': () => json(old) });
    const { container, done } = await open();
    expect(container.textContent).toContain('1 of 3 required checks done');
    expect(rows(container, 'Recommended')).toEqual([expect.stringContaining('Products'), expect.stringContaining('Shipping and tax')]);
    expect(rows(container, 'Required to publish')[1]).toContain('EmailSet up');
    done();
  });

  it('a failed load is an error with a way to try again', async () => {
    let up = false;
    serve({ 'GET /system/checklist': () => (up ? json(LIST) : json({ error: { message: 'database is restarting' } }, 503)) });
    const { container, done } = await open();
    expect(container.textContent).toContain('Could not load the setup checklist');
    expect(container.textContent).not.toContain('Checking what is set up');
    up = true;
    await click(button(container, 'Try again'));
    expect(container.textContent).toContain('Your site is not public yet');
    done();
  });
});

describe('publishing', () => {
  it('a refusal names what is missing, with links, and takes the focus', async () => {
    const sent = serve({
      'GET /system/checklist': () => json(LIST),
      'PATCH /settings/publish': () => json({ error: { code: 'READINESS_NOT_MET', message: 'readiness checks not met' }, failing: ['payments', 'something_new'] }, 409),
    });
    const { container, done } = await open();
    await click(button(container, 'Publish store'));
    const alert = container.querySelector('[role=alert]')!;
    expect(alert.textContent).toContain('Payments: No live payment method');
    expect(alert.textContent).toContain('something_new');
    expect(link(alert, 'Open payments')!.getAttribute('href')).toBe('/settings/payments');
    expect(document.activeElement!.contains(alert)).toBe(true);
    expect(sent.filter((s) => s.path === '/system/checklist')).toHaveLength(2);
    done();
  });

  it('another failure is told as it is, not as a checklist problem', async () => {
    serve({ 'GET /system/checklist': () => json(LIST), 'PATCH /settings/publish': () => json({ error: { code: 'FORBIDDEN', message: 'owners and managers only' } }, 403) });
    const { container, done } = await open();
    await click(button(container, 'Publish store'));
    expect(container.querySelector('[role=alert]')!.textContent).toContain('Owners and managers only.');
    done();
  });

  it('success refreshes the dashboard that shows this list', async () => {
    serve({ 'GET /system/checklist': () => json(LIST), 'PATCH /settings/publish': () => json({ published: true }) });
    const { container, client, done } = await open();
    const invalidate = vi.spyOn(client, 'invalidateQueries');
    await click(button(container, 'Publish store'));
    expect(refresh).toHaveBeenCalled();
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['dashboard', 'main'] });
    done();
  });
});
