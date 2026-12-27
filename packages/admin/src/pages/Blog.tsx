import { useRef, useState } from 'react';
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { Plus, Trash2 } from 'lucide-react';
import { api } from '../api';
import { useAuth } from '../auth';
import { Loading, ErrorNote, PageHeader, EmptyState, Badge } from '../components/ui';
import { useConfirmDialog } from '../components/ConfirmDialog';
import { useToast } from '../components/Toast';
import BlogPostForm from '../components/BlogPostForm';
import { EMPTY_BLOG_FORM, detailToForm, edited, formToPayload, landed, mergeSaved, type BlogDetail, type BlogForm, type BlogListItem } from '../components/blog-editor/blog-post-fields';
import { attempts, outcomeUnknown } from '../lib/attempt';
import { date } from '../lib/format';
import { confirmLeave, useLeaveGuard } from '../redesign/leave-guard';

/** The post in the editor. `key` is new each time a post is opened: an answer that arrives later belongs to the one it was asked for. */
interface Open { key: number; form: BlogForm; base: BlogForm }

const NOT_SAVED = 'No answer from the shop, and the post was not saved. Please try again.';
const UNKNOWN = "We can't tell whether the post was saved. Your text is still here; please try again.";

export default function Blog() {
  const { store } = useAuth();
  const qc = useQueryClient();
  const toast = useToast();
  const { confirm, dialog: confirmDialog } = useConfirmDialog();
  const key = ['blog', store?.slug];
  // The API lists newest-created first (the Vendure list sorted createdAt DESC).
  const { data, isLoading, error } = useQuery({ queryKey: key, queryFn: () => api.get<{ items: BlogListItem[] }>('/blog') });
  const [open, setOpen] = useState<Open | null>(null);
  const [saveError, setSaveError] = useState<string | null>(null);
  const asked = useRef(0); // the last row pressed
  const shown = useRef(0); // the key of the post in the editor
  const creates = useRef(attempts());
  const invalidate = () => qc.invalidateQueries({ queryKey: key });
  useLeaveGuard(!!open && edited(open.form, open.base), 'The changes to this post have not been saved.');

  const load = async (id: string) => detailToForm(await api.get<BlogDetail>(`/blog/${id}`));
  const show = (form: BlogForm | null) => {
    setSaveError(null);
    creates.current.done();
    shown.current++;
    setOpen(form && { key: shown.current, form, base: form });
  };
  const edit = async (id: string) => {
    const mine = ++asked.current;
    try {
      const form = await load(id);
      if (mine === asked.current && await confirmLeave()) show(form);
    } catch (e) { toast.error("Couldn't open the post", (e as Error).message); }
  };
  const leave = async (form: BlogForm | null) => { if (await confirmLeave()) { asked.current++; show(form); } };
  const change = (session: number, patch: Partial<BlogForm>) => setOpen((cur) => (cur?.key === session ? { ...cur, form: { ...cur.form, ...patch } } : cur));

  const save = useMutation({
    mutationFn: async ({ form, base }: Open): Promise<{ id: string; fresh: BlogForm | null }> => {
      const payload = formToPayload(form, base);
      let id = form.id;
      try {
        if (id) await api.patch(`/blog/${id}`, payload);
        else {
          const key = creates.current.key(payload);
          const create = () => api.post<{ id: string }>('/blog', payload, { 'idempotency-key': key });
          id = (await create().catch((e) => { if (outcomeUnknown(e)) return create(); throw e; })).id; // sent again it is the same post
        }
      } catch (e) {
        if (!outcomeUnknown(e)) throw e;
        if (!id) throw new Error(UNKNOWN);
        const now = await load(id).catch(() => null);
        if (!now) throw new Error(UNKNOWN);
        if (now.revision === form.revision) throw new Error(NOT_SAVED);
        if (!landed(form, now)) throw new Error('This post was changed elsewhere. Open it again to see the current version.');
        return { id, fresh: now };
      }
      // Read again: slug, automatic excerpt and revision are the server's. The post is saved even if this fails.
      return { id, fresh: await load(id).catch(() => null) };
    },
    onSuccess: ({ id, fresh }, sent) => {
      creates.current.done();
      setOpen((cur) => {
        if (cur?.key !== sent.key) return cur;
        setSaveError(null);
        const stored: BlogForm = fresh ? { ...fresh, body: sent.form.body } : { ...sent.form, id, revision: undefined };
        return { ...cur, base: stored, form: mergeSaved(cur.form, sent.form, stored) };
      });
      toast.success(sent.form.id ? 'Post saved' : 'Post created');
      invalidate();
    },
    // 409 carries the clear message (slug already in use / post changed in another tab).
    onError: (e, sent) => { if (sent.key === shown.current) setSaveError((e as Error).message); else toast.error("The post wasn't saved", (e as Error).message); },
  });
  const del = useMutation({
    mutationFn: (id: string) => api.del(`/blog/${id}`),
    onSuccess: (_gone, id) => { setOpen((cur) => (cur?.form.id === id ? null : cur)); invalidate(); },
    onError: (e) => toast.error("Couldn't delete the post", (e as Error).message),
  });
  const confirmDelete = async (id: string) => { if (await confirm({ title: 'Delete this post?', tone: 'danger', confirmLabel: 'Delete' })) del.mutate(id); };

  return (
    <>
      {confirmDialog}
      <PageHeader title="Blog" subtitle="Posts for the storefront blog." actions={
        <button className="btn-primary" onClick={() => void leave({ ...EMPTY_BLOG_FORM })}><Plus size={16} /> New post</button>
      } />

      {open && (
        <BlogPostForm key={open.key} value={open.form} onChange={(patch) => change(open.key, patch)} saving={save.isPending} error={saveError}
          onSave={() => save.mutate(open)} onCancel={() => void leave(null)}
          onDelete={open.form.id ? () => confirmDelete(open.form.id!) : undefined} />
      )}

      <div className="card overflow-hidden">
        {isLoading ? <Loading /> : error ? <ErrorNote message={(error as Error).message} /> : !data || data.items.length === 0 ? <EmptyState title="No posts yet" hint="Create your first post to get started." /> : (
          <table className="w-full">
            <thead><tr><th className="th">Title</th><th className="th">Status</th><th className="th">Date</th><th className="th">Read</th><th className="th">Tags</th><th className="th" /></tr></thead>
            <tbody>
              {data.items.map((p) => (
                <tr key={p.id} className="row-link" onClick={() => void edit(p.id)}>
                  <td className="td font-medium">{p.title}</td>
                  <td className="td"><Badge value={p.isPublished ? 'active' : 'draft'} label={p.isPublished ? 'Published' : 'Draft'} /></td>
                  <td className="td text-gray-500">{date(p.publishDate ?? p.createdAt)}</td>
                  <td className="td text-gray-500">{p.readingTime ? `${p.readingTime} min` : '—'}</td>
                  <td className="td text-gray-500 text-sm">{p.tags?.length ? p.tags.join(', ') : '—'}</td>
                  <td className="td"><button type="button" className="btn-ghost text-danger" aria-label={`Delete ${p.title}`} onClick={(e) => { e.stopPropagation(); void confirmDelete(p.id); }}><Trash2 size={14} /></button></td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </>
  );
}
