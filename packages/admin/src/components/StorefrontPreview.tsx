import { useState } from 'react';
import { Link } from 'react-router-dom';
import { useMutation, useQuery } from '@tanstack/react-query';
import { Copy, ExternalLink, RefreshCw } from 'lucide-react';
import { api, type StorefrontState } from '../api';
import { useAuth } from '../auth';
import { ErrorState, InlineAlert, Loading, Spinner } from './ui';

/** Where the preview link leads, from the server's own answer. An older server does not say, and then nothing is offered. */
function shopOf(identity: { storefront?: StorefrontState } | null | undefined): StorefrontState {
  const s = identity?.storefront;
  return s?.url && s.kind !== 'none' ? s : { kind: 'none', url: null, reason: s?.reason ?? 'not_configured' };
}

/** A link is shown only when it leads to the shop the server named: the same address, on this store. */
function safeLink(url: string | null | undefined, shop: string | null): string | null {
  try {
    if (!url || !shop) return null;
    const link = new URL(url), home = new URL(shop);
    return /^https?:$/.test(link.protocol) && link.origin === home.origin ? link.href : null;
  } catch { return null; }
}

const NONE: Record<NonNullable<StorefrontState['reason']>, string> = {
  not_configured: 'No storefront is connected to this store yet, so there is nothing to preview. Connect one and add its address to the store profile.',
  admin_address: 'The storefront address points at this admin, not at a shop. Correct it in the store profile.',
  other_store: 'The storefront address belongs to another store on this installation. Set this store’s own address in the store profile.',
};

/** The private preview of an unpublished shop. A new link replaces the one before, so it is made only when asked for. */
export function StorefrontPreview() {
  const { store } = useAuth();
  const [copied, setCopied] = useState<'done' | 'failed' | null>(null);
  const identity = useQuery({ queryKey: ['settings-identity', store?.slug], queryFn: () => api.get<{ storefront?: StorefrontState } | null>('/settings/identity') });
  const create = useMutation({ mutationFn: () => api.post<{ token: string; previewUrl: string | null }>('/settings/preview-token'), onMutate: () => setCopied(null) });

  if (identity.isLoading) return <Loading label="Looking for your storefront" />;
  if (identity.error) return <ErrorState title="Could not check your storefront" message={(identity.error as Error).message} onRetry={() => void identity.refetch()} />;
  const shop = shopOf(identity.data);
  if (shop.kind === 'none') {
    return (
      <div className="stack-y-3">
        <InlineAlert tone="neutral" title="No storefront to preview">{NONE[shop.reason ?? 'not_configured']}</InlineAlert>
        <Link to="/settings" className="btn-ghost w-full">Open the store profile</Link>
      </div>
    );
  }
  const link = safeLink(create.data?.previewUrl, shop.url);
  const copy = async () => {
    try { await navigator.clipboard.writeText(link!); setCopied('done'); } catch { setCopied('failed'); }
  };
  return (
    <div className="stack-y-3">
      <p className="text-sm text-gray-600">
        {shop.kind === 'bundled' ? 'SellRight serves your storefront at ' : 'Your storefront is at '}<span className="font-medium break-all">{shop.url}</span>.
      </p>
      {link ? (
        <>
          <a href={link} target="_blank" rel="noreferrer" className="btn-ghost w-full">Open storefront preview <ExternalLink size={14} aria-hidden="true" /><span className="sr-only">(opens in a new tab)</span></a>
          <button type="button" className="btn-ghost w-full" onClick={() => void copy()}><Copy size={14} aria-hidden="true" /> Copy preview link</button>
          <p role="status" className="text-xs text-gray-500">{copied === 'done' ? 'Link copied.' : copied === 'failed' ? 'The browser did not allow copying. Open the preview and copy its address.' : 'Anyone with this link can see the store before you publish it.'}</p>
        </>
      ) : (
        <>
          {create.isError && <InlineAlert tone="critical" title="Could not create a preview link">{(create.error as Error).message}</InlineAlert>}
          {create.data && <InlineAlert tone="attention" title="No preview link">The server has no address for this store’s shop. Check it in the store profile.</InlineAlert>}
          <button type="button" className="btn-ghost w-full" disabled={create.isPending} onClick={() => create.mutate()}>
            {create.isPending ? <><Spinner /> Creating a link…</> : create.isError || create.data ? <><RefreshCw size={14} aria-hidden="true" /> Try again</> : 'Create a preview link'}
          </button>
          <p className="text-xs text-gray-500">Private until you publish. A new link replaces the one before it.</p>
        </>
      )}
    </div>
  );
}
