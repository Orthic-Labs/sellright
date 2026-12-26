import { useMemo, useState } from 'react';
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { Link, useNavigate } from 'react-router-dom';
import { Plus } from 'lucide-react';
import { api, type CollectionRow } from '../api';
import { useAuth } from '../auth';
import { dayOf, nameOrder, newestFirst, siblings, tree } from '../lib/collection-order';
import { galleryWords, isPortfolio, sellsNothing } from '../lib/portfolio';
import { RowMenu } from '../redesign/product/RowMenu';
import { useToast } from '../components/Toast';
import { ActionMenu, Loading, ErrorNote, PageHeader, EmptyState, Spinner } from '../components/ui';

export default function Collections() {
  const { store } = useAuth();
  const portfolio = isPortfolio(store);
  const words = galleryWords(store);
  const noShop = sellsNothing(store);
  const nav = useNavigate();
  const qc = useQueryClient();
  const [creating, setCreating] = useState(false);
  const [name, setName] = useState('');

  const { data, isLoading, error } = useQuery({
    queryKey: ['collections', store?.slug],
    queryFn: () => api.get<{ items: CollectionRow[] }>('/collections'),
  });
  const create = useMutation({
    mutationFn: () => api.post<{ id: string }>('/collections', { name }),
    onSuccess: (r) => { setName(''); setCreating(false); qc.invalidateQueries({ queryKey: ['collections', store?.slug] }); nav(`/collections/${r.id}`); },
  });

  const toast = useToast();
  const rows = useMemo(() => data?.items ?? [], [data]);
  const placed = useMemo(() => tree(rows), [rows]);
  const order = useMutation({
    mutationFn: (to: CollectionRow[]) => api.put('/collections/reorder', { collectionIds: to.map((r) => r.id) }),
    onError: (e) => toast.error('The order was not saved', (e as Error).message),
    onSettled: () => qc.invalidateQueries({ queryKey: ['collections', store?.slug] }),
  });
  const move = (row: CollectionRow, by: (at: number, last: number) => number) => {
    const list = siblings(rows, row.parentId);
    const at = list.findIndex((r) => r.id === row.id);
    list.splice(by(at, list.length - 1), 0, ...list.splice(at, 1));
    order.mutate(list);
  };
  /** The ways to sort those inside a parent, or at the top. By day only when names carry one. */
  const sorts = (parentId: string | null, where: string) => {
    const list = siblings(rows, parentId);
    if (list.length < 2) return [];
    return [
      { label: `Sort ${where} by name`, disabled: order.isPending, onClick: () => order.mutate(nameOrder(list)) },
      ...(list.some((r) => dayOf(r.name)) ? [{ label: `Sort ${where} by date, newest first`, disabled: order.isPending, onClick: () => order.mutate(newestFirst(list)) }] : []),
    ];
  };
  const top = sorts(null, 'all');

  return (
    <>
      <PageHeader title={words.Many} subtitle={portfolio ? 'Your pictures, in the order you choose.' : 'Groups of products for navigation, and galleries of pictures.'} actions={<>
        {top.length > 0 && <ActionMenu label="Sort" items={top} />}
        <button className="btn-primary" onClick={() => setCreating((v) => !v)}><Plus size={16} /> New {words.one}</button>
      </>} />

      {creating && (
        <form className="card p-4 mb-4 flex items-end gap-2" onSubmit={(e) => { e.preventDefault(); create.mutate(); }}>
          <div className="flex-1"><label className="label">Name</label><input className="input" autoFocus value={name} onChange={(e) => setName(e.target.value)} placeholder={portfolio ? 'e.g. Street portraits' : 'e.g. Fixed Blades'} /></div>
          <button className="btn-primary" disabled={!name.trim() || create.isPending}>{create.isPending ? <Spinner className="text-white" /> : 'Create'}</button>
          <button type="button" className="btn-ghost" onClick={() => setCreating(false)}>Cancel</button>
        </form>
      )}
      {create.error && <div className="mb-4"><ErrorNote message={(create.error as Error).message} /></div>}

      <div className="card overflow-hidden">
        {isLoading ? <Loading /> : error ? <ErrorNote message={(error as Error).message} /> : !data || data.items.length === 0 ? (
          <EmptyState title={portfolio ? 'No galleries yet' : 'No collections yet'} hint={portfolio ? 'Create one and add your pictures.' : 'Create one to group products or show pictures.'} />
        ) : (
          <table className="w-full">
            <thead><tr><th className="th">{words.One}</th><th className="th">Handle</th>{!noShop && <th className="th text-right">Products</th>}<th className="th w-12"><span className="sr-only">Order</span></th></tr></thead>
            <tbody>
              {placed.map((cl) => {
                const list = siblings(rows, cl.parentId);
                const at = list.findIndex((r) => r.id === cl.id);
                const inside = sorts(cl.id, `the ${words.Many.toLowerCase()} inside`);
                return (
                <tr key={cl.id} className="row-link" onClick={() => nav(`/collections/${cl.id}`)}>
                  <td className="td font-medium" style={cl.depth ? { paddingLeft: `${1 + cl.depth * 1.25}rem` } : undefined}>
                    <Link to={`/collections/${cl.id}`} onClick={(e) => e.stopPropagation()}>{cl.name}</Link>
                  </td>
                  <td className="td font-mono text-xs text-gray-500">{cl.slug}</td>
                  {!noShop && <td className="td text-right text-gray-600">{cl.products}</td>}
                  <td className="td text-right rd" onClick={(e) => e.stopPropagation()}>{/* the menu's styles live in this scope */}
                    {(list.length > 1 || inside.length > 0) && <RowMenu label={`Order of ${cl.name}`} items={[
                      { label: 'Move up', disabled: order.isPending || at < 1, onClick: () => move(cl, (i) => i - 1) },
                      { label: 'Move down', disabled: order.isPending || at === list.length - 1, onClick: () => move(cl, (i) => i + 1) },
                      { label: 'Move to the start', disabled: order.isPending || at < 1, onClick: () => move(cl, () => 0) },
                      { label: 'Move to the end', disabled: order.isPending || at === list.length - 1, onClick: () => move(cl, (_, last) => last) },
                      ...(inside.length ? ['sep' as const, ...inside] : []),
                    ]} />}
                  </td>
                </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </div>
    </>
  );
}
