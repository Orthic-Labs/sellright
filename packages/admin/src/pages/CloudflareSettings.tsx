import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { ExternalLink } from 'lucide-react';
import { api } from '../api';
import { useAuth } from '../auth';
import { useConfirmDialog } from '../components/ConfirmDialog';
import { useToast } from '../components/Toast';
import { ErrorState, Field, FormSection, InlineAlert, Loading, PageHeader, Spinner } from '../components/ui';

type Connection = { zone: string; address: string; proxied: boolean; checkedAt: string };
type Status = { address: string | null; reason: string | null; managedByServer: boolean; connection: Connection | null };

/** Cloudflare's page for a new token, with name and permissions filled in. */
export const TOKEN_PAGE = `https://dash.cloudflare.com/profile/api-tokens?${new URLSearchParams({
  permissionGroupKeys: JSON.stringify([{ key: 'zone', type: 'read' }, { key: 'dns', type: 'read' }, { key: 'cache', type: 'purge' }]),
  accountId: '*', zoneId: 'all', name: 'SellRight',
})}`;

const host = (address: string) => address.replace(/^https:\/\//, '');

export default function CloudflareSettingsPage() {
  return (
    <>
      <PageHeader title="Cloudflare" subtitle="For a site whose domain is at Cloudflare: when something changes here, the copies that Cloudflare keeps of your pages are cleared, so visitors see it at once." />
      <CloudflareConnection />
    </>
  );
}

/** The connection itself, for its settings page and the first setup. */
export function CloudflareConnection() {
  const qc = useQueryClient();
  const toast = useToast();
  const { store } = useAuth();
  const { confirm, dialog } = useConfirmDialog();
  const key = ['cloudflare-settings'];
  const { data, isLoading, error } = useQuery({ queryKey: key, queryFn: () => api.get<Status>('/cloudflare/settings') });
  const [token, setToken] = useState('');

  const connect = useMutation({
    mutationFn: (sent: string) => api.put<{ connection: Connection }>('/cloudflare/settings', sent ? { token: sent } : {}),
    onSuccess: (r) => { setToken(''); qc.invalidateQueries({ queryKey: key }); toast.success(`Connected to ${r.connection.zone}`); },
    onError: (e) => toast.error('Not connected', (e as Error).message),
  });
  const remove = useMutation({
    mutationFn: () => api.del('/cloudflare/settings'),
    onSuccess: () => { qc.invalidateQueries({ queryKey: key }); toast.success('Cloudflare disconnected'); },
    onError: (e) => toast.error('Still connected', (e as Error).message),
  });

  if (isLoading) return <Loading />;
  if (error) return <ErrorState title="Couldn't load the Cloudflare settings" message={(error as Error).message} onRetry={() => qc.invalidateQueries({ queryKey: key })} />;
  if (!data) return null;
  const { connection } = data;
  const busy = connect.isPending || remove.isPending;
  const owner = store?.role === 'owner';

  return (
    <>
      {data.managedByServer
        ? <InlineAlert>Cloudflare is already set up in the server's configuration.</InlineAlert>
        : !data.address
          ? <InlineAlert tone="attention">{data.reason}</InlineAlert>
          : (
            <div className="stack-y-4">
              {connection && (
                <FormSection title="Connection">
                  {connection.address !== data.address
                    ? <InlineAlert tone="attention">Your site moved from {host(connection.address)} to {host(data.address)}. Check the connection again.</InlineAlert>
                    : connection.proxied
                      ? <InlineAlert tone="positive">{host(connection.address)} is connected through {connection.zone}. Checked {new Date(connection.checkedAt).toLocaleString()}.</InlineAlert>
                      : <InlineAlert tone="attention">The key works, but visitors of {host(connection.address)} do not go through Cloudflare. In Cloudflare, under DNS, switch the proxy on for this address, then check again.</InlineAlert>}
                  {owner && (
                    <div className="mt-3 flex gap-2">
                      <button type="button" className="btn-secondary" disabled={busy} onClick={() => connect.mutate('')}>{connect.isPending ? <Spinner /> : 'Check again'}</button>
                      <button type="button" className="btn-ghost" disabled={busy} onClick={async () => {
                        if (await confirm({ title: 'Disconnect Cloudflare?', description: 'The key is deleted here. Visitors may then see older pages for a while after a change. To end the key itself, delete it at Cloudflare too.', confirmLabel: 'Disconnect', tone: 'danger' })) remove.mutate();
                      }}>Disconnect</button>
                    </div>
                  )}
                </FormSection>
              )}
              {owner ? (
                <FormSection title={connection ? 'Use another key' : 'Connect'} description={`Make a key at Cloudflare and paste it here. The page opens with the permissions filled in: read the zone, read DNS, clear the cache. The key cannot change your domain. The domain of ${host(data.address)} is found by itself.`}>
                  <p className="mb-3"><a className="btn-secondary" href={TOKEN_PAGE} target="_blank" rel="noreferrer"><ExternalLink size={14} /> Make a key at Cloudflare</a></p>
                  <form onSubmit={(e) => { e.preventDefault(); if (token.trim()) connect.mutate(token.trim()); }}>
                    <Field label="Key" hint="Choose Continue to summary, then Create Token. Cloudflare shows the key once.">
                      <input className="input" type="password" value={token} onChange={(e) => setToken(e.target.value)} autoComplete="new-password" />
                    </Field>
                    <button type="submit" className="btn-primary mt-3" disabled={busy || !token.trim()}>{connect.isPending ? <Spinner className="text-white" /> : 'Test and save'}</button>
                  </form>
                </FormSection>
              ) : !connection && <InlineAlert>Only an owner can connect Cloudflare.</InlineAlert>}
            </div>
          )}
      {dialog}
    </>
  );
}
