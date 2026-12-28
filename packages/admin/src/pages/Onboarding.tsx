import { useEffect, useMemo, useRef, useState, type FormEvent } from 'react';
import { Link, useNavigate } from 'react-router-dom';
import { useQuery } from '@tanstack/react-query';
import { api, type StorefrontState } from '../api';
import { useAuth } from '../auth';
import { FirstRunShell } from '../components/FirstRunShell';
import { SetupServices } from '../components/SetupServices';
import { SiteKind, type Kind } from '../components/SiteKind';
import { Field, InlineAlert, Loading, Spinner } from '../components/ui';
import { ApiError } from '../lib/api-error';
import { currencyChoices } from '../lib/currencies';
import { focusFirstInvalid } from '../lib/form-focus';
import { isPortfolio, sellsNothing } from '../lib/portfolio';

type Errors = { name?: string; currency?: string };

/**
 * The first setup, on one screen of its own; the claim before it is Setup.tsx. Nothing here is required to reach the
 * dashboard, whose checklist covers everything else, so leaving halfway loses nothing.
 */
export default function Onboarding() {
  const { store, refresh } = useAuth();
  const navigate = useNavigate();
  const [name, setName] = useState(store?.name ?? '');
  const [currency, setCurrency] = useState(store?.currency ?? 'USD');
  const [kind, setKind] = useState<Kind>({ portfolio: isPortfolio(store), selling: !sellsNothing(store) });
  const { portfolio, selling } = kind;
  const choose = (next: Kind) => { setKind(next); setErrors({}); };
  const [errors, setErrors] = useState<Errors>({});
  const [failure, setFailure] = useState<string | null>(null);
  const [saving, setSaving] = useState(false);
  const form = useRef<HTMLFormElement>(null);
  const alert = useRef<HTMLDivElement>(null);
  const currencies = useMemo(() => currencyChoices(store?.currency ?? ''), [store?.currency]);
  const identity = useQuery({ queryKey: ['settings-identity', store?.slug], queryFn: () => api.get<{ storefront?: StorefrontState } | null>('/settings/identity') });
  useEffect(() => { if (Object.values(errors).some(Boolean)) focusFirstInvalid(form.current); }, [errors]);
  useEffect(() => { if (failure) alert.current?.focus(); }, [failure]);

  if (!store) return <div className="h-full grid place-items-center"><Loading /></div>;

  async function finish(e: FormEvent) {
    e.preventDefault();
    if (saving) return;
    setFailure(null);
    const problems: Errors = {};
    if (!name.trim()) problems.name = portfolio ? 'Enter a name for the site.' : 'Enter a name for the store.';
    setErrors(problems);
    if (Object.keys(problems).length) return;
    setSaving(true);
    try {
      await api.patch('/settings/store', selling ? { name: name.trim(), currency } : { name: name.trim() });
      if (selling === sellsNothing(store) || portfolio !== isPortfolio(store)) await api.patch('/settings/selling', kind);
      await refresh();
      navigate('/', { replace: true });
    } catch (err) {
      const about = err instanceof ApiError && err.status === 400 ? err.param ?? /^(name|currency)\b/i.exec(err.message)?.[1]?.toLowerCase() : undefined;
      if (about === 'name' || about === 'currency') setErrors({ [about]: (err as Error).message });
      else setFailure(err instanceof Error ? err.message : 'The store was not saved. Try again.');
      setSaving(false);
    }
  }

  return (
    <FirstRunShell title="What are you making?" intro="You can change all of this later." leave={<Link to="/" className="text-gray-500 hover:text-ink hover:underline">Do this later</Link>}
      site={{ kind, name, currency, address: identity.data?.storefront?.url?.replace(/^https?:\/\/|\/$/g, '') }}>
      <div ref={alert} tabIndex={-1} className="focus:outline-hidden">{failure && <div className="mb-4"><InlineAlert tone="critical" title="Not saved">{failure}</InlineAlert></div>}</div>
      <div className="stack-y-5">
        <form ref={form} id="first-setup" onSubmit={finish} className="stack-y-5" noValidate aria-busy={saving}>
          {/* A portfolio starts without a shop; a shop always sells. */}
          <SiteKind kind={kind} onKind={(p) => choose({ portfolio: p, selling: !p })} onSelling={(sells) => choose({ portfolio: true, selling: sells })} />
          <div className={`grid gap-3 ${selling ? 'sm:grid-cols-[3fr_2fr]' : ''}`}>
            <Field label={portfolio ? 'Site name' : 'Store name'} required error={errors.name}>
              <input className="input" name="organization" autoComplete="organization" maxLength={200} value={name} onChange={(e) => setName(e.target.value)} />
            </Field>
            {selling && (
              <Field label="Currency" required error={errors.currency}>
                <select className="input" name="currency" value={currency} onChange={(e) => setCurrency(e.target.value)}>
                  {currencies.map((c) => <option key={c.code} value={c.code}>{c.label}</option>)}
                </select>
              </Field>
            )}
          </div>
        </form>
        <SetupServices storage={portfolio} />
        <div>
          <button className="btn-primary w-full" form="first-setup" disabled={saving}>
            {saving ? <><Spinner /> Saving…</> : portfolio ? 'Create my portfolio' : 'Create my shop'}
          </button>
          <p className="mt-2 text-center text-xs text-gray-500">Then look at it and publish it. Until then nobody else sees it.</p>
          <p role="status" className="sr-only">{saving ? 'Saving' : ''}</p>
        </div>
      </div>
    </FirstRunShell>
  );
}
