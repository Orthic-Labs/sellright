import { useRef, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { Plus, X } from 'lucide-react';
import { useNavigate } from 'react-router-dom';
import { api, downloadOriginal, thumbUrl, uploadAsset, type GalleryPage, type GalleryPicture } from '../api';
import { RowMenu } from '../redesign/product/RowMenu';
import { ErrorNote, Loading } from './ui';
import { useToast } from './Toast';

type Failed = { key: string; file: File; reason: string };

/** The whole gallery, because a new order has to name every picture. The server holds up to 2,000 and sends 100 at a time. */
async function wholeGallery(base: string): Promise<GalleryPage> {
  const first = await api.get<GalleryPage>(`${base}?page=1&pageSize=100`);
  const items = [...first.items];
  for (let page = 2; items.length < first.total; page++) {
    const next = await api.get<GalleryPage>(`${base}?page=${page}&pageSize=100`);
    if (!next.items.length) break;
    items.push(...next.items);
  }
  return { ...first, items };
}

/** The pictures of a collection that are not products (#578). Every change is saved at once. */
export function GalleryCard({ collectionId, storeSlug, name, sells }: { collectionId: string; storeSlug?: string; name: string; sells: boolean }) {
  const nav = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const input = useRef<HTMLInputElement>(null);
  const base = `/collections/${collectionId}/assets`;
  const key = ['gallery', storeSlug, collectionId];
  const { data, isLoading, error } = useQuery({ queryKey: key, queryFn: () => wholeGallery(base) });
  const [progress, setProgress] = useState<{ done: number; of: number } | null>(null);
  const [saving, setSaving] = useState(false);
  const [failed, setFailed] = useState<Failed[]>([]);
  const busy = saving || progress !== null;
  const items = data?.items ?? [];
  const cover = data?.coverAssetId ?? items[0]?.assetId;

  const save = async (what: string, change: () => Promise<unknown>) => {
    setSaving(true);
    try { await change(); } catch (e) { toast.error(`${what} failed`, (e as Error).message); }
    finally { await qc.invalidateQueries({ queryKey: key }); setSaving(false); }
  };
  const move = (from: number, to: number) => {
    const ids = items.map((p) => p.assetId);
    ids.splice(to, 0, ...ids.splice(from, 1));
    return save('Move', () => api.put(`${base}/reorder`, { assetIds: ids }));
  };
  const remove = (p: GalleryPicture) => save('Remove', async () => {
    await api.del(`${base}/${p.assetId}`);
    const wasCover = data?.coverAssetId === p.assetId, order = items.map((x) => x.assetId);
    if (wasCover) await api.patch(`/collections/${collectionId}`, { imageAssetId: null });
    toast.push({
      tone: 'info', title: 'Picture removed from this gallery.', ttl: 10000,
      action: { label: 'Undo', onClick: () => void save('Undo', async () => {
        await api.post(base, { assetIds: [p.assetId] });
        // Back to its place, among whatever the gallery holds by now.
        const now = (await wholeGallery(base)).items.map((x) => x.assetId);
        const before = order.slice(0, order.indexOf(p.assetId)).reverse().find((id) => now.includes(id));
        const ids = now.filter((id) => id !== p.assetId);
        ids.splice(before ? ids.indexOf(before) + 1 : 0, 0, p.assetId);
        await api.put(`${base}/reorder`, { assetIds: ids });
        if (wasCover) await api.patch(`/collections/${collectionId}`, { imageAssetId: p.assetId });
      }) },
    });
  });

  /** A draft with this picture. Price and stock follow on its own page; once it is active, visitors of the gallery find it from the picture. */
  const sell = (p: GalleryPicture, n: number) => save('Sell', async () => {
    const made = await api.post<{ id: string }>('/products', { name: p.alt || `${name}, picture ${n}`, status: 'draft' });
    await api.post(`/products/${made.id}/assets`, { assetId: p.assetId });
    await api.patch(`/products/${made.id}`, { featuredAssetId: p.assetId });
    nav(`/products/${made.id}`);
  });

  /** One after another: the server decodes one image at a time. Each is added when it arrives, so a break loses nothing. */
  const upload = async (files: File[]) => {
    const missed: Failed[] = [];
    for (const [i, file] of files.entries()) {
      setProgress({ done: i, of: files.length });
      try {
        const a = await uploadAsset(file, undefined, true);
        await api.post(base, { assetIds: [a.id] });
      } catch (e) { missed.push({ key: `${Date.now()}-${i}`, file, reason: (e as Error).message }); }
    }
    setFailed((f) => [...f, ...missed]);
    setProgress(null);
    await qc.invalidateQueries({ queryKey: key });
    const added = files.length - missed.length;
    if (added) toast.success(added === 1 ? 'Picture added' : `${added} pictures added`);
  };
  const retry = () => { const files = failed.map((f) => f.file); setFailed([]); void upload(files); };

  return (
    <section className="lg:col-span-2 card overflow-hidden" aria-label="Pictures">
      <div className="px-4 py-3 border-b border-gray-100 flex items-center justify-between gap-3">
        <h2 className="text-sm font-semibold">Pictures ({data?.total ?? 0})</h2>
        <button type="button" className="btn-ghost py-1 px-2" disabled={busy || !data} onClick={() => input.current?.click()}><Plus size={14} /> Add pictures</button>
        <input ref={input} type="file" accept="image/*" multiple hidden aria-label="Choose pictures to upload" onChange={(e) => {
          const files = [...(e.target.files ?? [])].sort((a, b) => a.name.localeCompare(b.name, undefined, { numeric: true }));
          e.currentTarget.value = '';
          if (files.length) void upload(files);
        }} />
      </div>
      <div role="status" className={progress ? 'px-4 pt-3 text-xs text-gray-500' : 'sr-only'}>{progress ? `Uploading ${progress.done + 1} of ${progress.of}. Keep this page open.` : ''}</div>
      {failed.length > 0 && (
        <div role="alert" className="mx-4 mt-3 text-sm">
          {failed.map((f) => (
            <div key={f.key} className="flex items-center gap-2 py-1">
              <span className="flex-1"><b>{f.file.name}</b> was not added: {f.reason}</span>
              <button type="button" className="text-gray-400 hover:text-danger" aria-label={`Dismiss ${f.file.name}`} onClick={() => setFailed((x) => x.filter((y) => y.key !== f.key))}><X size={14} /></button>
            </div>
          ))}
          <button type="button" className="btn-ghost py-1 px-2" disabled={busy} onClick={retry}>Try again</button>
        </div>
      )}
      {isLoading ? <Loading /> : error ? <ErrorNote message={(error as Error).message} /> : items.length === 0 ? (
        <div className="p-6 text-sm text-gray-400 text-center">No pictures yet. Add some to show this collection as a gallery.</div>
      ) : (
        <ul className="p-4 grid grid-cols-2 sm:grid-cols-3 md:grid-cols-4 gap-2" aria-busy={busy}>
          {items.map((p, i) => (
            <li key={p.assetId} className="relative aspect-square rounded-md overflow-hidden bg-gray-100">
              <img src={thumbUrl(p.path)} alt={p.alt || `Picture ${i + 1}`} loading="lazy" decoding="async" className="absolute inset-0 w-full h-full object-cover" />
              {p.assetId === cover && <span className="absolute left-1.5 top-1.5 text-xs font-semibold px-1.5 rounded bg-white text-ink">Cover</span>}
              <span className="rd">{/* the menu's styles live in this scope */}
              <RowMenu label={`Actions for picture ${i + 1}`} style={{ position: 'absolute', right: 4, top: 4, width: 28, height: 28, background: 'rgb(var(--surface))', border: '1px solid rgb(var(--text-subtle))' }} items={[
                { label: 'Use as cover', disabled: busy || data?.coverAssetId === p.assetId, onClick: () => void save('Cover', () => api.patch(`/collections/${collectionId}`, { imageAssetId: p.assetId })) },
                { label: 'Move earlier', disabled: busy || i === 0, onClick: () => void move(i, i - 1) },
                { label: 'Move later', disabled: busy || i === items.length - 1, onClick: () => void move(i, i + 1) },
                { label: 'Move to the start', disabled: busy || i === 0, onClick: () => void move(i, 0) },
                { label: 'Move to the end', disabled: busy || i === items.length - 1, onClick: () => void move(i, items.length - 1) },
                ...(p.original ? [{ label: 'Download original', onClick: () => void downloadOriginal(p.assetId).catch((e) => toast.error('Download failed', (e as Error).message)) }] : []),
                ...(!sells ? [] : p.productId ? [{ label: 'Open its product', onClick: () => nav(`/products/${p.productId}`) }] : [{ label: 'Sell this picture', disabled: busy, onClick: () => void sell(p, i + 1) }]),
                'sep', { label: 'Remove', danger: true, disabled: busy, onClick: () => void remove(p) },
              ]} />
              </span>
            </li>
          ))}
        </ul>
      )}
    </section>
  );
}
