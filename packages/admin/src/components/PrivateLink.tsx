import { useId, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Copy } from 'lucide-react';
import { api, type CollectionDetail, type StorefrontState } from '../api';
import { useConfirmDialog } from './ConfirmDialog';
import { useToast } from './Toast';

/** The private link of a gallery (#584): who has it sees the pictures, also while the gallery is hidden from the site. */
export function PrivateLink({ col, storeSlug }: { col: CollectionDetail; storeSlug?: string }) {
  const qc = useQueryClient();
  const toast = useToast();
  const uid = useId();
  const { confirm, dialog } = useConfirmDialog();
  const [copied, setCopied] = useState<'done' | 'failed' | null>(null);
  const site = useQuery({ queryKey: ['settings-identity', storeSlug], queryFn: () => api.get<{ storefront?: StorefrontState } | null>('/settings/identity') }).data?.storefront?.url;
  const change = useMutation({
    mutationFn: (what: 'make' | 'remove') => (what === 'make' ? api.post(`/collections/${col.id}/link`) : api.del(`/collections/${col.id}/link`)),
    onMutate: () => setCopied(null),
    onSuccess: async (_d, what) => {
      await qc.invalidateQueries({ queryKey: ['collection', storeSlug, col.id] });
      toast.success(what === 'make' ? 'Private link made' : 'Private link removed');
    },
    onError: (e) => toast.error('The private link was not changed', (e as Error).message),
  });
  const link = col.shareKey ? `${(site ?? '').replace(/\/+$/, '')}/private/${col.shareKey}/` : null;
  const copy = async () => { try { await navigator.clipboard.writeText(link!); setCopied('done'); } catch { setCopied('failed'); } };
  const renew = async () => { if (await confirm({ title: 'Make a new link?', description: 'The link you have given out stops working.', confirmLabel: 'Make a new link' })) change.mutate('make'); };
  const remove = async () => { if (await confirm({ title: 'Remove the private link?', description: 'Nobody can open the gallery with it any more.', confirmLabel: 'Remove link' })) change.mutate('remove'); };

  return (
    <>
    <section className="card p-4 stack-y-3" aria-label="Private link">
      <h2 className="text-sm font-semibold">Private link</h2>
      {link ? (
        <>
          <div>
            <label className="label" htmlFor={uid}>Link for your client</label>
            <input id={uid} className="input" readOnly value={link} onFocus={(e) => e.currentTarget.select()} />
          </div>
          <button type="button" className="btn-primary w-full" disabled={!site} onClick={() => void copy()}><Copy size={14} aria-hidden="true" /> Copy link</button>
          <p role="status" className="text-xs text-gray-500">
            {copied === 'done' ? 'Link copied.' : copied === 'failed' ? 'The browser did not allow copying. Select the link and copy it.' : !site ? 'Set the address of your site in the store profile first.' : 'Anyone with this link can see the pictures of this gallery. Search engines are told to leave it out.'}
          </p>
          <div className="flex gap-2">
            <button type="button" className="btn-ghost flex-1" disabled={change.isPending} onClick={() => void renew()}>New link</button>
            <button type="button" className="btn-ghost flex-1" disabled={change.isPending} onClick={() => void remove()}>Remove link</button>
          </div>
        </>
      ) : (
        <>
          <p className="text-xs text-gray-500">Show this gallery to a client without putting it on the site. Galleries inside it need links of their own.</p>
          <button type="button" className="btn-ghost w-full" disabled={change.isPending} onClick={() => change.mutate('make')}>Make a private link</button>
        </>
      )}
      {col.published && <p className="text-xs text-gray-500">This gallery is set to be visible on the site. To keep it private, untick “Visible on the site” above and save.</p>}
    </section>
    {dialog}
    </>
  );
}
