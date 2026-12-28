import { useState, type ReactNode } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Check, Cloud, ExternalLink, HardDrive } from 'lucide-react';
import { api } from '../api';
import { TOKEN_PAGE } from '../pages/CloudflareSettings';
import { BucketForm } from './ConnectBucket';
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
      <button className="btn-primary w-full" disabled={!token.trim() || connect.isPending}>{connect.isPending ? <><Spinner /> Checking the key…</> : 'Connect'}</button>
    </form>
  );
}
