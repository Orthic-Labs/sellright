import { useId, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, type CollectionDetail, type CollectionRow } from '../api';
import { over } from '../lib/expected';
import { ErrorNote } from './ui';
import { useToast } from './Toast';

/** The name, the text and the place of a collection. */
export function CollectionSettings({ col, storeSlug }: { col: CollectionDetail; storeSlug?: string }) {
  const qc = useQueryClient();
  const toast = useToast();
  const uid = useId();
  const [loaded, setLoaded] = useState<object>(col); // as the form was filled; a refetch must not hide somebody else's change
  const [name, setName] = useState(col.name);
  const [description, setDescription] = useState(col.description ?? '');
  const [parentId, setParentId] = useState(col.parentId ?? '');
  const [published, setPublished] = useState(col.published);
  const { data } = useQuery({ queryKey: ['collections', storeSlug], queryFn: () => api.get<{ items: CollectionRow[] }>('/collections') });

  // A collection cannot go inside itself or one of its own; the server refuses that too.
  const rows = data?.items ?? [];
  const within = new Set([col.id]);
  for (let size = 0; size !== within.size;) { size = within.size; for (const r of rows) if (r.parentId && within.has(r.parentId)) within.add(r.id); }

  const save = useMutation({
    mutationFn: async () => {
      const body = { name: name.trim(), description: description.trim() || null, parentId: parentId || null, published };
      await api.patch(`/collections/${col.id}`, over(body, loaded));
      return body;
    },
    onSuccess: (saved) => {
      setLoaded(saved);
      void qc.invalidateQueries({ queryKey: ['collection', storeSlug, col.id] });
      void qc.invalidateQueries({ queryKey: ['collections', storeSlug] });
      toast.success('Collection saved');
    },
  });

  return (
    <form className="card p-4 stack-y-3" aria-label="Collection settings" onSubmit={(e) => { e.preventDefault(); save.mutate(); }}>
      <h2 className="text-sm font-semibold">Settings</h2>
      <div><label className="label" htmlFor={`${uid}n`}>Name</label><input id={`${uid}n`} className="input" required value={name} onChange={(e) => setName(e.target.value)} /></div>
      <div><label className="label" htmlFor={`${uid}d`}>Description</label><textarea id={`${uid}d`} className="input" rows={3} value={description} onChange={(e) => setDescription(e.target.value)} /></div>
      <div>
        <label className="label" htmlFor={`${uid}p`}>Inside</label>
        <select id={`${uid}p`} className="input" disabled={!data} value={parentId} onChange={(e) => setParentId(e.target.value)}>
          <option value="">Nothing (top level)</option>
          {rows.filter((r) => !within.has(r.id)).map((r) => <option key={r.id} value={r.id}>{r.name}</option>)}
        </select>
      </div>
      <label className="flex items-center gap-2 text-sm"><input type="checkbox" checked={published} onChange={(e) => setPublished(e.target.checked)} /> Visible on the site</label>
      <p className="text-xs text-gray-400">A hidden gallery also hides the galleries inside it.</p>
      {save.error && <ErrorNote message={(save.error as Error).message} />}
      <button className="btn-primary" disabled={!name.trim() || save.isPending}>Save</button>
    </form>
  );
}
