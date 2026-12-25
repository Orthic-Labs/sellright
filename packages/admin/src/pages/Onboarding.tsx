import { useEffect, useRef, useState, type FormEvent } from 'react';
import { useNavigate } from 'react-router-dom';
import { api } from '../api';
import { useAuth } from '../auth';
import { FirstRunShell } from '../components/FirstRunShell';
import { StorefrontPreview } from '../components/StorefrontPreview';
import { Field, InlineAlert, Loading, Spinner } from '../components/ui';
import { ApiError } from '../lib/api-error';
import { focusFirstInvalid } from '../lib/form-focus';

// The country is not stored: it only suggests a currency. Extend the list as real installs need more.
const COUNTRY_CURRENCY: Array<{ code: string; label: string; currency: string }> = [
  { code: 'US', label: 'United States', currency: 'USD' },
  { code: 'CA', label: 'Canada', currency: 'CAD' },
  { code: 'GB', label: 'United Kingdom', currency: 'GBP' },
  { code: 'AU', label: 'Australia', currency: 'AUD' },
  { code: 'DE', label: 'Germany', currency: 'EUR' },
  { code: 'FR', label: 'France', currency: 'EUR' },
  { code: 'IN', label: 'India', currency: 'INR' },
];

type Errors = { name?: string; currency?: string };

/**
 * Steps 2 and 3 of first run; step 1 (the claim) is Setup.tsx. Nothing here is required to reach the dashboard, whose
 * checklist covers everything else, so leaving halfway loses nothing.
 */
export default function Onboarding() {
  const { store, refresh } = useAuth();
  const navigate = useNavigate();
  const [step, setStep] = useState<'basics' | 'preview'>('basics');
  const [name, setName] = useState(store?.name ?? '');
  const [currency, setCurrency] = useState(store?.currency ?? 'USD');
  const [country, setCountry] = useState('');
  const [selling, setSelling] = useState(store?.selling !== false);
  const [errors, setErrors] = useState<Errors>({});
  const [failure, setFailure] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const form = useRef<HTMLFormElement>(null);
  const alert = useRef<HTMLDivElement>(null);
  const second = useRef<HTMLDivElement>(null);
  useEffect(() => { if (Object.values(errors).some(Boolean)) focusFirstInvalid(form.current); }, [errors]);
  useEffect(() => { if (failure) alert.current?.focus(); }, [failure]);
  useEffect(() => { if (step === 'preview') second.current?.focus(); }, [step]);

  if (!store) return <div className="h-full grid place-items-center"><Loading /></div>;

  async function saveBasics(e: FormEvent) {
    e.preventDefault();
    if (saving) return;
    setFailure(null);
    const problems: Errors = {};
    if (!name.trim()) problems.name = selling ? 'Enter a name for the store.' : 'Enter a name for the site.';
    if (selling && !/^[A-Z]{3}$/.test(currency)) problems.currency = 'Enter the three-letter code of a currency, such as USD.';
    setErrors(problems);
    if (Object.keys(problems).length) return;
    setSaving(true);
    try {
      await api.patch('/settings/store', selling ? { name: name.trim(), currency } : { name: name.trim() });
      if (selling !== (store?.selling !== false)) await api.patch('/settings/selling', { selling });
      await refresh();
      setStep('preview');
    } catch (err) {
      const about = err instanceof ApiError && err.status === 400 ? err.param ?? /^(name|currency)\b/i.exec(err.message)?.[1]?.toLowerCase() : undefined;
      if (about === 'name' || about === 'currency') setErrors({ [about]: (err as Error).message });
      else setFailure(err instanceof Error ? err.message : 'The store was not saved. Try again.');
    } finally {
      setSaving(false);
    }
  }

  if (step === 'preview') {
    return (
      <FirstRunShell inApp title={selling ? 'Your storefront preview' : 'Your site preview'}>
        <div ref={second} tabIndex={-1} className="stack-y-4 mt-2 focus:outline-hidden" aria-label="Step 2 of 2: your preview" role="group">
          <StorefrontPreview />
          <InlineAlert tone="info">
            {selling
              ? 'The setup checklist on your dashboard covers everything else: products, domain, payments, email, shipping, tax, the recovery kit and off-site backup. Publish once you’re ready.'
              : 'The setup checklist on your dashboard covers everything else: domain, email, the recovery kit and off-site backup. Add your first gallery, and publish once you’re ready.'}
          </InlineAlert>
          <button className="btn-primary w-full" onClick={() => navigate('/', { replace: true })}>Go to dashboard</button>
        </div>
      </FirstRunShell>
    );
  }
  return (
    <FirstRunShell inApp title="What are you making?">
      <p className="text-sm text-gray-500 mb-4">You can change this later in Settings.</p>
      <div ref={alert} tabIndex={-1} className="focus:outline-hidden">{failure && <div className="mb-4"><InlineAlert tone="critical" title="Not saved">{failure}</InlineAlert></div>}</div>
      <form ref={form} onSubmit={saveBasics} className="stack-y-4" noValidate aria-busy={saving}>
        <fieldset className="stack-y-2">
          <legend className="sr-only">Kind of site</legend>
          {([[true, 'An online shop', 'Products, a cart and a checkout. Galleries too, if you like.'], [false, 'A portfolio', 'Galleries of your pictures, with nothing for sale.']] as const).map(([sells, title, text]) => (
            <label key={title} className={`panel border p-3 flex items-start gap-3 cursor-pointer text-sm ${selling === sells ? 'border-brand' : 'border-line'}`}>
              <input type="radio" className="mt-0.5" name="kind" value={sells ? 'shop' : 'portfolio'} checked={selling === sells} onChange={() => { setSelling(sells); setErrors({}); }} />
              <span><span className="font-medium">{title}</span><span className="block text-gray-500">{text}</span></span>
            </label>
          ))}
        </fieldset>
        <Field label={selling ? 'Store name' : 'Site name'} required error={errors.name}>
          <input className="input" name="organization" autoComplete="organization" maxLength={200} value={name} onChange={(e) => setName(e.target.value)} />
        </Field>
        {selling && <>
        <Field label="Suggest a currency for" hint="Fills in the currency below. The country itself is not saved.">
          <select className="input" name="country" autoComplete="country" value={country} onChange={(e) => {
            setCountry(e.target.value);
            const match = COUNTRY_CURRENCY.find((c) => c.code === e.target.value);
            if (match) setCurrency(match.currency);
          }}>
            <option value="">Choose a country</option>
            {COUNTRY_CURRENCY.map((c) => <option key={c.code} value={c.code}>{c.label}</option>)}
          </select>
        </Field>
        <Field label="Currency" required error={errors.currency} hint="Prices, payments and refunds are in this currency.">
          <input className="input" name="currency" autoComplete="off" autoCapitalize="characters" spellCheck={false} value={currency} onChange={(e) => setCurrency(e.target.value.toUpperCase())} maxLength={3} />
        </Field>
        </>}
        <button className="btn-primary w-full" disabled={saving}>
          {saving ? <><Spinner className="text-white" /> Saving…</> : 'Continue'}
        </button>
        <p role="status" className="sr-only">{saving ? 'Saving' : ''}</p>
      </form>
    </FirstRunShell>
  );
}
