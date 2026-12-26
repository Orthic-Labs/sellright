import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from '../api';
import { useAuth } from '../auth';
import { checklistLabel, failingChecks } from '../lib/checklist';
import { useConfirmDialog } from './ConfirmDialog';
import { SiteKind, type Kind } from './SiteKind';
import { ErrorState, FormSection, InlineAlert, Loading } from './ui';
import { useToast } from './Toast';

/** Whether the site is a shop or a portfolio, and whether a portfolio sells. Without selling it has no cart, checkout or product page. */
export function SellingSetting({ canManage }: { canManage: boolean }) {
  const { store, refresh } = useAuth();
  const qc = useQueryClient();
  const toast = useToast();
  const { confirm, dialog } = useConfirmDialog();
  const key = ['settings-identity', store?.slug];
  const { data, error, refetch } = useQuery({ queryKey: key, queryFn: () => api.get<{ selling?: boolean; portfolio?: boolean } | null>('/settings/identity') });
  const save = useMutation({
    mutationFn: (kind: Kind) => api.patch('/settings/selling', kind),
    onSuccess: async (_r, kind) => {
      toast.success(!kind.portfolio ? 'The site is a shop' : kind.selling ? 'The site is a portfolio that sells' : 'The site is a portfolio without a shop');
      await qc.invalidateQueries({ queryKey: key });
      await refresh(); // the menu follows
    },
  });
  const now: Kind = { selling: data?.selling !== false, portfolio: data?.portfolio === true || data?.selling === false };
  const change = async (next: Kind) => {
    if (now.selling && !next.selling && !(await confirm({
      title: 'Close the shop?', tone: 'danger', confirmLabel: 'Close the shop',
      description: 'Visitors can no longer see products, fill a cart or pay. To open it again, a public site needs its payments, shipping and tax set up.',
    }))) return;
    save.mutate(next);
  };
  const failing = failingChecks(save.error);
  return (
    <FormSection title="Kind of site" description="A portfolio opens with your galleries. It can sell as well, or have no shop at all. Orders you already have keep working.">
      {error ? <ErrorState title="Could not load this setting" message={(error as Error).message} onRetry={() => void refetch()} /> : data === undefined ? <Loading /> : (
        <div className="stack-y-4">
          <SiteKind kind={now} disabled={!canManage || save.isPending} onKind={(portfolio) => void change({ portfolio, selling: portfolio ? now.selling : true })}
            onSelling={(selling) => void change({ portfolio: true, selling })} />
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
