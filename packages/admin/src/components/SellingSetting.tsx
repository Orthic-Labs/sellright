import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from '../api';
import { useAuth } from '../auth';
import { checklistLabel, failingChecks } from '../lib/checklist';
import { useConfirmDialog } from './ConfirmDialog';
import { ErrorState, FormSection, InlineAlert, Loading } from './ui';
import { useToast } from './Toast';

/** Whether the site is a shop. Off, it has no cart, checkout or product page, and opens without a payment method. */
export function SellingSetting({ canManage }: { canManage: boolean }) {
  const { store, refresh } = useAuth();
  const qc = useQueryClient();
  const toast = useToast();
  const { confirm, dialog } = useConfirmDialog();
  const key = ['settings-identity', store?.slug];
  const { data, error, refetch } = useQuery({ queryKey: key, queryFn: () => api.get<{ selling?: boolean } | null>('/settings/identity') });
  const save = useMutation({
    mutationFn: (selling: boolean) => api.patch<{ selling: boolean }>('/settings/selling', { selling }),
    onSuccess: async (r) => {
      toast.success(r.selling ? 'The site sells again' : 'The site no longer sells');
      await qc.invalidateQueries({ queryKey: key });
      await refresh(); // the menu follows
    },
  });
  const change = async (selling: boolean) => {
    if (!selling && !(await confirm({
      title: 'Close the shop?', tone: 'danger', confirmLabel: 'Close the shop',
      description: 'Visitors can no longer see products, fill a cart or pay. To open it again, a public site needs its payments, shipping and tax set up.',
    }))) return;
    save.mutate(selling);
  };
  const failing = failingChecks(save.error);
  const selling = data?.selling !== false;
  return (
    <FormSection title="Selling" description="Turn this off for a portfolio or a gallery that has nothing to sell.">
      {error ? <ErrorState title="Could not load this setting" message={(error as Error).message} onRetry={() => void refetch()} /> : data === undefined ? <Loading /> : (
        <div className="stack-y-4">
          <label className="flex items-start gap-2 text-sm">
            <input type="checkbox" className="mt-0.5" checked={selling} disabled={!canManage || save.isPending} onChange={(e) => void change(e.target.checked)} />
            <span>
              <span className="font-medium">This site sells products</span>
              <span className="block text-gray-500">Without it, visitors see no shop, cart or checkout. Orders you already have keep working.</span>
            </span>
          </label>
          {save.isError && (
            <InlineAlert tone="critical" title="Not changed">
              {failing?.length ? `The site is public. Set this up first: ${failing.map(checklistLabel).join(', ')}.` : (save.error as Error).message}
            </InlineAlert>
          )}
        </div>
      )}
      {dialog}
    </FormSection>
  );
}
