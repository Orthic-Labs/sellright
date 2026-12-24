// @vitest-environment jsdom
// A connection or wallet answer is shown only for the store, provider, mode and keys it was given for.
import { act } from 'react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { button, click, field, json, later, mount, press, serve, settle, type, type Sent } from '../test/screen';
import PaymentsSettings from './PaymentsSettings';

let slug = 'main';
vi.mock('../auth', () => ({ useAuth: () => ({ store: { slug, role: 'owner' } }) }));
const success = vi.fn();
vi.mock('../components/Toast', () => ({ useToast: () => ({ success, error: vi.fn() }) }));

type Field = { envManaged: boolean; configured: boolean; last4: string | null; updatedAt?: string | null };
const set = (last4: string, updatedAt = '2026-01-01T00:00:00.000Z'): Field => ({ envManaged: false, configured: true, last4, updatedAt });
const none: Field = { envManaged: false, configured: false, last4: null, updatedAt: null };
let creds: Record<string, Record<string, Field>>;
let settings: { stripeMode: string; payments: Record<string, unknown> };
const reads = { 'GET /payments/settings': () => json(creds), 'GET /settings/store': () => json(settings) };

beforeEach(() => {
  slug = 'main'; success.mockClear(); localStorage.clear(); sessionStorage.clear();
  HTMLDialogElement.prototype.showModal ??= function (this: HTMLDialogElement) { this.open = true; };
  HTMLDialogElement.prototype.close ??= function (this: HTMLDialogElement) { this.open = false; };
  creds = {
    stripe: { 'test:publishableKey': set('ptst'), 'test:secretKey': set('stst'), 'live:publishableKey': set('pliv'), 'live:secretKey': set('sliv') },
    nmi: { 'test:securityKey': set('nmit'), 'test:tokenizationKey': set('tokt') },
    sezzle: { 'sandbox:publicKey': none, 'sandbox:privateKey': none, 'production:publicKey': set('pubk'), 'production:privateKey': set('prvk') },
  };
  settings = { stripeMode: 'test', payments: { stripe: true } };
});
afterEach(() => vi.unstubAllGlobals());

const card = (c: HTMLElement, name: string) => [...c.querySelectorAll('section.card')].find((s) => s.querySelector('h2')!.textContent === name) as HTMLElement;
const radio = (scope: HTMLElement, name: string) => [...scope.querySelectorAll<HTMLElement>('[role=radio]')].find((r) => r.textContent === name)!;
const row = (scope: HTMLElement, name: string) => [...scope.querySelectorAll('.setrow')].find((r) => r.querySelector('.k')!.textContent === name) as HTMLElement;
const connection = (scope: HTMLElement) => row(scope, 'Connection').textContent!;

describe('connection results', () => {
  it('belong to the mode that was tested', async () => {
    serve({ ...reads, 'POST /payments/settings/stripe/test/verify': () => json({ ok: true }) });
    const { container, done } = await mount(<PaymentsSettings />);
    const stripe = card(container, 'Stripe');
    await click(button(stripe, 'Test connection'));
    expect(connection(stripe)).toContain('Connection OK');
    await click(radio(stripe, 'Live keys'));
    expect(connection(stripe)).toContain('Not tested');
    await click(radio(stripe, 'Test keys'));
    expect(connection(stripe)).toContain('Connection OK');
    done();
  });

  it('an answer that arrives after the view moved on is not shown for the other mode', async () => {
    const answer = later();
    serve({ ...reads, 'POST /payments/settings/stripe/test/verify': () => answer.reply });
    const { container, done } = await mount(<PaymentsSettings />);
    const stripe = card(container, 'Stripe');
    await click(button(stripe, 'Test connection'));
    await click(radio(stripe, 'Live keys'));
    expect(button(stripe, 'Test connection')!.disabled).toBe(false);
    await answer.send(json({ ok: true }));
    expect(connection(stripe)).toContain('Not tested');
    done();
  });

  it('an answer about keys that were replaced meanwhile is dropped', async () => {
    const answer = later();
    serve({ ...reads, 'POST /payments/settings/stripe/test/verify': () => answer.reply });
    const { container, client, done } = await mount(<PaymentsSettings />);
    const stripe = card(container, 'Stripe');
    await click(button(stripe, 'Test connection'));
    creds.stripe!['test:secretKey'] = set('stst', '2026-02-01T00:00:00.000Z'); // the same last four, saved again
    await act(async () => { await client.invalidateQueries(); }); await settle();
    await answer.send(json({ ok: true }));
    expect(connection(stripe)).not.toContain('Connection OK');
    done();
  });

  it('do not follow to another store', async () => {
    serve({ ...reads, 'POST /payments/settings/stripe/test/verify': () => json({ ok: true }) });
    const { container, client, done } = await mount(<PaymentsSettings />);
    await click(button(card(container, 'Stripe'), 'Test connection'));
    slug = 'second';
    await act(async () => { await client.invalidateQueries(); }); await settle();
    await click(radio(card(container, 'NMI'), 'Live keys')); // any render after the switch
    expect(connection(card(container, 'Stripe'))).toContain('Not tested');
    done();
  });

  it('a passed test stops counting once the keys change', async () => {
    settings.payments.stripe = { enabled: true, test: { verifiedAt: '2026-01-15T00:00:00.000Z' } };
    serve(reads);
    let s = await mount(<PaymentsSettings />);
    expect(connection(card(s.container, 'Stripe'))).toContain('Last test passed');
    s.done();
    creds.stripe!['test:secretKey'] = set('new1', '2026-01-20T00:00:00.000Z');
    s = await mount(<PaymentsSettings />);
    expect(connection(card(s.container, 'Stripe'))).toContain('Keys changed since the last test');
    s.done();
  });
});

it('wallet domains belong to the mode they were registered for', async () => {
  serve({ ...reads, 'POST /payments/settings/stripe/test/payment-method-domains': () => json({ mode: 'test', domains: [{ domain: 'shop.example.com', outcome: 'created', applePay: 'active', googlePay: 'active' }] }) });
  const { container, done } = await mount(<PaymentsSettings />);
  const stripe = card(container, 'Stripe');
  await click(button(stripe, 'Register domains'));
  expect(stripe.textContent).toContain('shop.example.com: Apple Pay active');
  await click(radio(stripe, 'Live keys'));
  expect(stripe.textContent).not.toContain('shop.example.com');
  done();
});

it('the arrow keys change which keys are viewed, never which checkout uses', async () => {
  const sent = serve(reads);
  const { container, done } = await mount(<PaymentsSettings />);
  const stripe = card(container, 'Stripe');
  const before = sent.length;
  radio(stripe, 'Test keys').focus();
  for (const [key, now] of [['ArrowRight', 'Live keys'], ['ArrowRight', 'Test keys'], ['ArrowLeft', 'Live keys'], ['Home', 'Test keys'], ['End', 'Live keys']] as const) {
    await press(key);
    expect(document.activeElement!.textContent).toBe(now);
    expect(radio(stripe, now).getAttribute('aria-checked')).toBe('true');
    expect(stripe.querySelectorAll('[role=radio][tabindex="0"]')).toHaveLength(1);
  }
  expect(row(stripe, 'Checkout uses').textContent).toContain('Test keys');
  expect(sent.length).toBe(before);
  done();
});

describe('a provider that tests two keys together', () => {
  const dialog = () => document.querySelector('dialog[open]') as HTMLElement;
  const open = async (container: HTMLElement, mode?: string) => {
    const sezzle = card(container, 'Sezzle');
    if (mode) await click(radio(sezzle, mode));
    await click(button(row(sezzle, 'Public key'), /^(Add key|Replace)$/));
  };
  const writes = (sent: Sent[]) => sent.filter((s) => s.method !== 'GET').map((s) => [s.method, s.path, s.body]);

  it('replaces both in one tested step', async () => {
    const sent = serve({ ...reads, 'POST /payments/settings/sezzle/production/verify': () => json({ ok: true, tested: 'candidate' }), 'PUT /payments/settings/sezzle/production': () => json({ ok: true }) });
    const { container, done } = await mount(<PaymentsSettings />);
    await open(container, 'Production keys');
    await type(field(dialog(), 'New public key'), 'pub-new-1111');
    await type(field(dialog(), 'New private key (optional)'), 'prv-new-2222');
    await click(button(dialog(), 'Test and save'));
    const fields = { publicKey: 'pub-new-1111', privateKey: 'prv-new-2222' };
    expect(writes(sent)).toEqual([['POST', '/payments/settings/sezzle/production/verify', { fields }], ['PUT', '/payments/settings/sezzle/production', { fields }]]);
    done();
  });

  it('saves the first key of a pair and says it is not tested yet', async () => {
    const sent = serve({ ...reads, 'PUT /payments/settings/sezzle/sandbox': () => json({ ok: true }) });
    const { container, done } = await mount(<PaymentsSettings />);
    await open(container);
    expect(dialog().textContent).toContain('saved but not tested');
    await type(field(dialog(), 'New public key'), 'pub-first-1');
    await click(button(dialog(), 'Save'));
    expect(writes(sent)).toEqual([['PUT', '/payments/settings/sezzle/sandbox', { fields: { publicKey: 'pub-first-1' } }]]);
    expect(success.mock.calls[0]![1]).toContain('Add the private key');
    done();
  });

  it('a rejected key is not saved', async () => {
    const sent = serve({ ...reads, 'POST /payments/settings/sezzle/production/verify': () => json({ ok: false, error: 'unauthorized', tested: 'candidate' }) });
    const { container, done } = await mount(<PaymentsSettings />);
    await open(container, 'Production keys');
    await type(field(dialog(), 'New public key'), 'pub-wrong');
    await click(button(dialog(), 'Test and save'));
    expect(dialog().querySelector('[role=alert]')!.textContent).toContain('rejected this key (unauthorized)');
    expect(writes(sent)).toHaveLength(1);
    done();
  });
});
