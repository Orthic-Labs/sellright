import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from '../api';
import { browserViews, normalizeViews, type SavedView } from './orders-helpers';

const PATH = '/preferences/orders.views';

/** What the server holds. A person without any yet brings the views of this browser along, once per store. */
async function load(): Promise<SavedView[]> {
  const { value } = await api.get<{ value: unknown }>(PATH);
  if (value != null) return normalizeViews(value);
  const old = browserViews();
  if (old.length) await api.put(PATH, { value: old }).catch(() => undefined); // read-only access or no network: shown all the same
  return old;
}

/** The signed-in person's saved order views in this store, the same on every computer (#646). */
export function useOrderViews(store: string | undefined) {
  const qc = useQueryClient();
  const key = ['order-views', store];
  const q = useQuery({ queryKey: key, queryFn: load, enabled: !!store });
  const m = useMutation({
    // Starts from what the server holds now: another tab or computer may have changed it since this page was opened.
    mutationFn: async (edit: (now: SavedView[]) => SavedView[]) => {
      const next = edit(await load());
      await api.put(PATH, { value: next });
      return next;
    },
    onSuccess: (next) => qc.setQueryData(key, next),
  });
  return { views: q.data ?? [], change: m.mutateAsync, saving: m.isPending };
}
