import { useState, type FormEvent } from 'react';
import { useMutation } from '@tanstack/react-query';
import { Copy, ExternalLink } from 'lucide-react';
import { api } from '../api';
import { useAuth } from '../auth';
import { Field, InlineAlert, Spinner } from './ui';

/** Cloudflare's page for a new key, with the permissions filled in: R2, and the name of the account it is in. */
export const R2_KEY_PAGE = `https://dash.cloudflare.com/profile/api-tokens?${new URLSearchParams({
  permissionGroupKeys: JSON.stringify([{ key: 'workers_r2', type: 'edit' }, { key: 'account_settings', type: 'read' }]),
  accountId: '*', zoneId: 'all', name: 'SellRight pictures',
})}`;

/** What lets a browser on this admin's address send files to the bucket. */
export const corsRule = () => JSON.stringify([{ AllowedOrigins: [window.location.origin], AllowedMethods: ['PUT'], AllowedHeaders: ['content-type'], MaxAgeSeconds: 3600 }], null, 2);

type Answer = { connected: boolean; accounts?: Array<{ id: string; name: string }> };

const bucketFor = (name: string | undefined) => `${(name ?? '').toLowerCase().replace(/[^a-z0-9]+/g, '-').replace(/^-+|-+$/g, '').slice(0, 50) || 'my'}-originals`;

/** One Cloudflare key; the server makes the bucket, its rule for uploads and its keys. */
export function ConnectR2({ onSaved }: { onSaved: () => void }) {
  const { store } = useAuth();
  const [token, setToken] = useState('');
  const [bucket, setBucket] = useState(() => bucketFor(store?.name || store?.slug));
  const [account, setAccount] = useState('');
  const connect = useMutation({
    mutationFn: () => api.post<Answer>('/storage/r2', { token: token.trim(), bucket: bucket.trim(), origin: window.location.origin, ...(account ? { account } : {}) }),
    onSuccess: (r) => { if (r.connected) onSaved(); else setAccount(r.accounts?.[0]?.id ?? ''); },
  });
  const accounts = connect.data?.accounts;
  const ready = !!token.trim() && !!bucket.trim();
  return (
    <form className="stack-y-4 text-sm" onSubmit={(e) => { e.preventDefault(); if (ready && !connect.isPending) connect.mutate(); }}>
      {connect.isError && <InlineAlert tone="critical" title="Not connected">{(connect.error as Error).message}</InlineAlert>}
      <div>
        <p>Make a key at Cloudflare. The permissions are filled in: choose <b>Continue to summary</b>, then <b>Create Token</b>.</p>
        <a className="btn-secondary mt-2" href={R2_KEY_PAGE} target="_blank" rel="noreferrer">Open Cloudflare <ExternalLink size={14} aria-hidden="true" /></a>
      </div>
      <Field label="Paste the key" hint="It works for every R2 bucket of your account. A key limited to one bucket goes in the other form.">
        <input className="input" type="password" value={token} onChange={(e) => { setToken(e.target.value); setAccount(''); connect.reset(); }} autoComplete="new-password" />
      </Field>
      {!!accounts?.length && (
        <Field label="Which Cloudflare account?">
          <select className="input" value={account} onChange={(e) => setAccount(e.target.value)}>{accounts.map((a) => <option key={a.id} value={a.id}>{a.name || a.id}</option>)}</select>
        </Field>
      )}
      <Field label="Bucket" hint="Made for you, and private. A bucket you already have works too.">
        <input className="input" value={bucket} onChange={(e) => setBucket(e.target.value)} autoComplete="off" spellCheck={false} />
      </Field>
      <button className="btn-primary w-full" disabled={!ready || connect.isPending}>{connect.isPending ? <><Spinner /> Setting up the bucket…</> : 'Connect'}</button>
    </form>
  );
}

const EMPTY = { endpoint: '', bucket: '', accessKeyId: '', secretAccessKey: '' };

function OwnKeys({ onSaved, onDone }: { onSaved: () => void; onDone: () => void }) {
  const [form, setForm] = useState(EMPTY);
  const [copied, setCopied] = useState(false);
  const set = (name: keyof typeof EMPTY) => (e: { target: { value: string } }) => setForm((f) => ({ ...f, [name]: e.target.value }));
  const connect = useMutation({
    mutationFn: async () => {
      await api.put('/storage/settings', { ...form, region: 'auto' });
      const tested = await api.post<{ working: boolean; error?: string }>('/storage/settings/test', {});
      if (!tested.working) throw new Error(tested.error || 'The bucket did not answer as expected.');
    },
    onSettled: onSaved,
  });
  if (connect.isSuccess) {
    return (
      <div className="stack-y-4 text-sm">
        <InlineAlert tone="positive">The bucket works.</InlineAlert>
        <p>One more thing at the bucket, so your browser may upload to it: in its settings, under <b>CORS policy</b>, paste this rule.</p>
        <pre className="input overflow-x-auto text-xs" style={{ whiteSpace: 'pre' }}>{corsRule()}</pre>
        <div className="flex gap-2">
          <button type="button" className="btn-secondary flex-1" onClick={() => { void navigator.clipboard.writeText(corsRule()).then(() => setCopied(true), () => setCopied(false)); }}><Copy size={14} aria-hidden="true" /> {copied ? 'Copied' : 'Copy the rule'}</button>
          <button type="button" className="btn-primary flex-1" onClick={onDone}>Done</button>
        </div>
      </div>
    );
  }
  const submit = (e: FormEvent) => { e.preventDefault(); if (Object.values(form).every((v) => v.trim())) connect.mutate(); };
  return (
    <form className="stack-y-3 text-sm" onSubmit={submit}>
      {connect.isError && <InlineAlert tone="critical" title="Not working yet">{(connect.error as Error).message}</InlineAlert>}
      <p>A bucket of its own, not public, and a key that may read, write and delete in that bucket only.</p>
      <Field label="Endpoint" hint="Cloudflare R2: https://<account ID>.r2.cloudflarestorage.com"><input className="input" value={form.endpoint} onChange={set('endpoint')} autoComplete="off" inputMode="url" /></Field>
      <Field label="Bucket"><input className="input" value={form.bucket} onChange={set('bucket')} autoComplete="off" /></Field>
      <Field label="Access key ID"><input className="input" value={form.accessKeyId} onChange={set('accessKeyId')} autoComplete="off" /></Field>
      <Field label="Secret access key"><input className="input" type="password" value={form.secretAccessKey} onChange={set('secretAccessKey')} autoComplete="new-password" /></Field>
      <button className="btn-primary w-full" disabled={connect.isPending || !Object.values(form).every((v) => v.trim())}>{connect.isPending ? <><Spinner /> Testing the bucket…</> : 'Connect'}</button>
    </form>
  );
}

/** The dialog's contents: one key for R2, or the bucket's own keys for any service. */
export function BucketForm({ onSaved, onDone }: { onSaved: () => void; onDone: () => void }) {
  const [own, setOwn] = useState(false);
  return (
    <>
      {own ? <OwnKeys onSaved={onSaved} onDone={onDone} /> : <ConnectR2 onSaved={() => { onSaved(); onDone(); }} />}
      <button type="button" className="mt-3 w-full text-center text-xs text-gray-500 hover:text-ink hover:underline" onClick={() => setOwn(!own)}>
        {own ? 'Use Cloudflare R2 with one key instead' : 'Use Amazon S3, another service, or a key for one bucket'}
      </button>
    </>
  );
}
