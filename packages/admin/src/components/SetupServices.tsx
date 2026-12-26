import { useState, type FormEvent, type ReactNode } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Check, Cloud, Copy, ExternalLink, HardDrive } from 'lucide-react';
import { api } from '../api';
import { TOKEN_PAGE } from '../pages/CloudflareSettings';
import { corsRule } from '../pages/StorageSettings';
import { Field, InlineAlert, Modal, Spinner } from './ui';

type Cloudflare = { address: string | null; managedByServer: boolean; connection: { zone: string; proxied: boolean } | null };
type Storage = { config: { bucket: string; verifiedAt?: string } | null };

/** The services a first setup can connect: a line each, and a dialog for the one that is chosen. Neither is needed. */
export function SetupServices({ storage }: { storage: boolean }) {
  const qc = useQueryClient();
  const [open, setOpen] = useState<'cloudflare' | 'storage' | null>(null);
  const cloudflare = useQuery({ queryKey: ['cloudflare-settings'], queryFn: () => api.get<Cloudflare>('/cloudflare/settings') });
  const bucket = useQuery({ queryKey: ['storage-settings'], queryFn: () => api.get<Storage>('/storage/settings'), enabled: storage });
  const close = () => setOpen(null);
  const cf = cloudflare.data, config = bucket.data?.config;
  return (
    <section aria-labelledby="services">
      <h2 id="services" className="text-sm font-medium">Connect <span className="font-normal text-gray-500">(optional, also later in Settings)</span></h2>
      <ul className="mt-2 rounded-xl border border-line bg-surface rule-y rule-line">
        <Service icon={<Cloud size={18} />} name="Cloudflare" done={!!cf && (cf.managedByServer || !!cf.connection)} ready={!!cf?.address}
          text={cf?.managedByServer ? 'Set up on the server' : cf?.connection ? (cf.connection.proxied ? `Connected to ${cf.connection.zone}` : `${cf.connection.zone} found, but its proxy is off`)
            : cf && !cf.address ? 'Possible once the site has its own address' : 'Visitors see your changes at once'} onOpen={() => setOpen('cloudflare')} />
        {storage && <Service icon={<HardDrive size={18} />} name="Private originals" done={!!config?.verifiedAt} ready={!!bucket.data}
          text={config?.verifiedAt ? `Kept in ${config.bucket}` : config ? 'Not working yet' : 'Keep full-size files in your own R2 or S3 bucket'} onOpen={() => setOpen('storage')} />}
      </ul>
      <Modal open={open === 'cloudflare'} title="Connect Cloudflare" onClose={close}>
        <CloudflareForm onDone={() => { void qc.invalidateQueries({ queryKey: ['cloudflare-settings'] }); close(); }} />
      </Modal>
      <Modal open={open === 'storage'} title="Connect a private bucket" onClose={close}>
        <BucketForm onSaved={() => void qc.invalidateQueries({ queryKey: ['storage-settings'] })} onDone={close} />
      </Modal>
    </section>
  );
}

function Service({ icon, name, text, done, ready, onOpen }: { icon: ReactNode; name: string; text: string; done: boolean; ready: boolean; onOpen: () => void }) {
  return (
    <li className="flex items-center gap-3 px-3.5 py-2.5">
      <span className="text-gray-500" aria-hidden="true">{icon}</span>
      <span className="min-w-0 flex-1 text-sm"><span className="block font-medium">{name}</span><span className="block text-xs text-gray-500">{text}</span></span>
      {done ? <span className="inline-flex items-center gap-1 text-xs font-medium text-success"><Check size={14} aria-hidden="true" /> Connected</span>
        : ready && <button type="button" className="btn-ghost btn-sm" onClick={onOpen}>Connect<span className="sr-only"> {name}</span></button>}
    </li>
  );
}

function CloudflareForm({ onDone }: { onDone: () => void }) {
  const [token, setToken] = useState('');
  const connect = useMutation({ mutationFn: () => api.put('/cloudflare/settings', { token: token.trim() }), onSuccess: onDone });
  return (
    <form className="stack-y-4 text-sm" onSubmit={(e) => { e.preventDefault(); if (token.trim()) connect.mutate(); }}>
      {connect.isError && <InlineAlert tone="critical" title="Not connected">{(connect.error as Error).message}</InlineAlert>}
      <div>
        <p>Make a key at Cloudflare. The permissions are filled in: choose <b>Continue to summary</b>, then <b>Create Token</b>.</p>
        <a className="btn-secondary mt-2" href={TOKEN_PAGE} target="_blank" rel="noreferrer">Open Cloudflare <ExternalLink size={14} aria-hidden="true" /></a>
      </div>
      <Field label="Paste the key" hint="It can clear the cache and read your domain, and cannot change it.">
        <input className="input" type="password" value={token} onChange={(e) => setToken(e.target.value)} autoComplete="new-password" />
      </Field>
      <button className="btn-primary w-full" disabled={!token.trim() || connect.isPending}>{connect.isPending ? <><Spinner className="text-white" /> Checking the key…</> : 'Connect'}</button>
    </form>
  );
}

const EMPTY = { endpoint: '', bucket: '', accessKeyId: '', secretAccessKey: '' };

function BucketForm({ onSaved, onDone }: { onSaved: () => void; onDone: () => void }) {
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
      <button className="btn-primary w-full" disabled={connect.isPending || !Object.values(form).every((v) => v.trim())}>{connect.isPending ? <><Spinner className="text-white" /> Testing the bucket…</> : 'Connect'}</button>
    </form>
  );
}
