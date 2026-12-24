import { useEffect, useRef, useState, type FormEvent, type ReactNode } from 'react';
import { Link, Navigate, useSearchParams } from 'react-router-dom';
import { auth } from '../api';
import { useAuth } from '../auth';
import { FirstRunShell } from '../components/FirstRunShell';
import { Field, InlineAlert, Spinner } from '../components/ui';
import { ApiError, waitPhrase } from '../lib/api-error';
import { adminHref } from '../lib/base-path';
import { focusFirstInvalid } from '../lib/form-focus';
import { claimInstall } from '../lib/install-status';

type FieldName = 'name' | 'email' | 'password' | 'confirm';
type Errors = Partial<Record<FieldName, string>>;
const MIN_PASSWORD = 12;

function check(v: Record<FieldName, string>): Errors {
  const e: Errors = {};
  if (!v.name.trim()) e.name = 'Enter your name.';
  if (!v.email.trim()) e.email = 'Enter your email address.';
  else if (!/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(v.email.trim())) e.email = 'Enter a full email address, like name@example.com.';
  if (v.password.length < MIN_PASSWORD) e.password = `Use at least ${MIN_PASSWORD} characters.`;
  if (!v.confirm) e.confirm = 'Enter the password again.';
  else if (v.confirm !== v.password) e.confirm = 'The passwords do not match.';
  return e;
}

/**
 * The claim screen, step 1 of first run. Reached via the link `sellright setup-link` prints: /setup?token=... . It is
 * public, so it talks to /v1/setup/claim itself. A successful claim sets the session cookie and hands over to
 * /onboarding. `claimed`: the installation already has an owner, so there is nothing to fill in.
 */
export default function Setup({ claimed = false }: { claimed?: boolean }) {
  const { me } = useAuth();
  const [params] = useSearchParams();
  const token = params.get('token') ?? '';
  const [values, setValues] = useState<Record<FieldName, string>>({ name: '', email: '', password: '', confirm: '' });
  const [errors, setErrors] = useState<Errors>({});
  const [failure, setFailure] = useState<ReactNode>(null);
  const [busy, setBusy] = useState(false);
  const form = useRef<HTMLFormElement>(null);
  const alert = useRef<HTMLDivElement>(null);

  // A refused form is not cleared: focus goes to the first field to correct, or to the message when no field is at fault.
  useEffect(() => { if (Object.values(errors).some(Boolean)) focusFirstInvalid(form.current); }, [errors]);
  useEffect(() => { if (failure) alert.current?.focus(); }, [failure]);

  if (me) return <Navigate to="/" replace />;
  if (claimed) {
    return (
      <FirstRunShell title="This installation already has an owner">
        <p className="text-sm text-gray-500 mt-2">A claim link works once, and it has been used.</p>
        <Link to="/login" className="btn-primary w-full mt-4">Sign in</Link>
      </FirstRunShell>
    );
  }
  if (!token) {
    return (
      <FirstRunShell title="No setup token">
        <p className="text-sm text-gray-500 mt-2">This page needs a claim link. <ClaimLinkHelp /></p>
      </FirstRunShell>
    );
  }

  const change = (k: FieldName) => (e: { target: { value: string } }) => {
    const { value } = e.target;
    setValues((v) => ({ ...v, [k]: value }));
  };

  function refused(e: unknown) {
    if (!(e instanceof ApiError)) { setFailure('Something went wrong. Nothing you typed is lost; try again.'); return; }
    if (e.status === 429) { setFailure(e.retryAfter === undefined && e.code === 'RATE_LIMITED' ? sentence(e.message) : `Too many attempts. Try again ${waitPhrase(e.retryAfter)}.`); return; }
    if (e.status === 404) {
      setFailure(<>This claim link is not valid any more: it was used, it expired, or a newer one replaced it. <ClaimLinkHelp /> If you already created the owner account, <Link className="underline" to="/login" reloadDocument>sign in</Link>.</>);
      return;
    }
    if (e.param === 'name' || e.param === 'email' || e.param === 'password') { setErrors({ [e.param]: sentence(e.message) }); return; }
    setFailure(sentence(e.message));
  }

  async function submit(e: FormEvent) {
    e.preventDefault();
    if (busy) return;
    setFailure(null);
    const problems = check(values);
    setErrors(problems);
    if (Object.keys(problems).length) return;
    setBusy(true);
    try {
      const done = await claimInstall({ token, name: values.name.trim(), email: values.email.trim(), password: values.password });
      auth.store = done.storeSlug ?? null;
      // A full page load: whether the installation is claimed is asked once per load.
      window.location.assign(adminHref('/onboarding'));
    } catch (err) {
      refused(err);
      setBusy(false);
    }
  }

  return (
    <FirstRunShell title="Claim your installation">
      <p className="text-sm text-gray-500 mb-4">Create the owner account for this SellRight install. This link works once.</p>
      <div ref={alert} tabIndex={-1} className="focus:outline-hidden">{failure && <div className="mb-4"><InlineAlert tone="critical">{failure}</InlineAlert></div>}</div>
      <form ref={form} onSubmit={submit} className="stack-y-4" noValidate aria-busy={busy}>
        <Field label="Your name" required error={errors.name}>
          <input className="input" name="name" autoComplete="name" autoFocus maxLength={200} value={values.name} onChange={change('name')} />
        </Field>
        <Field label="Email" required error={errors.email} hint="You sign in with this address.">
          <input className="input" type="email" name="email" autoComplete="email" value={values.email} onChange={change('email')} />
        </Field>
        <Field label="Password" required error={errors.password} hint={`At least ${MIN_PASSWORD} characters. Never the same as any database password or key.`}>
          <input className="input" type="password" name="new-password" autoComplete="new-password" value={values.password} onChange={change('password')} />
        </Field>
        <Field label="Confirm password" required error={errors.confirm}>
          <input className="input" type="password" name="confirm-password" autoComplete="new-password" value={values.confirm} onChange={change('confirm')} />
        </Field>
        <button className="btn-primary w-full" disabled={busy}>
          {busy ? <><Spinner className="text-white" /> Creating your account…</> : 'Claim this installation'}
        </button>
        <p role="status" className="sr-only">{busy ? 'Creating your account' : ''}</p>
      </form>
    </FirstRunShell>
  );
}

const sentence = (s: string) => `${s.charAt(0).toUpperCase()}${s.slice(1)}`;

function ClaimLinkHelp() {
  return <>On the server, run <code className="font-mono text-xs bg-gray-100 px-1 py-0.5 rounded-sm">sellright setup-link</code> and open the URL it prints.</>;
}
