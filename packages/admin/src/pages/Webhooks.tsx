import { useState } from 'react';
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { Plus, Trash2, Copy, Check } from 'lucide-react';
import { api } from '../api';
import { useAuth } from '../auth';
import { Loading, ErrorNote, PageHeader, EmptyState, Badge, Spinner } from '../components/ui';
import { useToast } from '../components/Toast';
import { useConfirmDialog } from '../components/ConfirmDialog';

interface WebhookEndpoint {
  id: string;
  url: string;
  topics: string[];
  enabled: boolean;
}

interface CreateResponse {
  id: string;
  secret: string;
}

const TOPIC_OPTIONS = [
  'order.created',
  'order.paid',
  'order.shipped',
  'order.refunded',
  '*',
];

function SecretCallout({ secret, onDismiss }: { secret: string; onDismiss: () => void }) {
  const [copied, setCopied] = useState(false);

  const copy = async () => {
    await navigator.clipboard.writeText(secret);
    setCopied(true);
    setTimeout(() => setCopied(false), 2000);
  };

  return (
    <div className="mb-4 rounded-lg border border-warning/30 bg-warning-soft p-4">
      <p className="text-sm font-semibold text-amber-800 mb-1">Copy your signing secret — it won't be shown again</p>
      <p className="text-xs text-warning mb-3">Store this secret somewhere safe. Use it to verify webhook payloads by checking the <code className="font-mono bg-warning-soft px-1 rounded-sm">X-Webhook-Signature</code> header on incoming requests.</p>
      <div className="flex items-center gap-2">
        <code className="flex-1 font-mono text-xs bg-surface border border-warning/30 rounded-sm px-3 py-2 text-amber-900 break-all select-all">{secret}</code>
        <button
          className="btn-ghost flex items-center gap-1.5 text-warning border border-warning/30 hover:bg-warning-soft shrink-0"
          onClick={copy}
          type="button"
        >
          {copied ? <Check size={14} className="text-success" /> : <Copy size={14} />}
          {copied ? 'Copied' : 'Copy'}
        </button>
      </div>
      <button className="mt-3 text-xs text-warning underline" type="button" onClick={onDismiss}>I've saved it — dismiss</button>
    </div>
  );
}

export default function WebhooksPage() {
  const { store } = useAuth();
  const qc = useQueryClient();

  const [showForm, setShowForm] = useState(false);
  const [formUrl, setFormUrl] = useState('');
  const [formTopics, setFormTopics] = useState('');
  const [newSecret, setNewSecret] = useState<string | null>(null);
  const toast = useToast();
  const { confirm, dialog: confirmDialog } = useConfirmDialog();

  const key = ['webhooks', store?.slug];
  const { data, isLoading, error } = useQuery({
    queryKey: key,
    queryFn: () => api.get<{ items: WebhookEndpoint[] }>('/webhooks'),
  });
  const invalidate = () => qc.invalidateQueries({ queryKey: key });

  const parseTopics = (raw: string): string[] =>
    raw.split(',').map((t) => t.trim()).filter(Boolean);

  const create = useMutation({
    mutationFn: () =>
      api.post<CreateResponse>('/webhooks', {
        url: formUrl.trim(),
        topics: parseTopics(formTopics),
      }),
    onSuccess: (res) => {
      setShowForm(false);
      setFormUrl('');
      setFormTopics('');
      setNewSecret(res.secret);
      invalidate();
    },
  });

  const toggle = useMutation({
    mutationFn: (w: WebhookEndpoint) =>
      api.patch(`/webhooks/${w.id}`, { enabled: !w.enabled }),
    onSuccess: (_d, w) => { invalidate(); toast.success(w.enabled ? 'Webhook disabled' : 'Webhook enabled', w.url); },
    onError: (e) => toast.error('Could not update webhook', (e as Error).message),
  });

  const del = useMutation({
    mutationFn: (id: string) => api.del(`/webhooks/${id}`),
    onSuccess: () => { invalidate(); toast.success('Webhook endpoint deleted'); },
    onError: (e) => toast.error('Could not delete webhook endpoint', (e as Error).message),
  });

  return (
    <>
      {confirmDialog}
      <PageHeader
        title="Webhooks"
        subtitle="Receive HTTP POST notifications when events occur in your store."
        actions={
          <button
            className="btn-primary"
            onClick={() => { setShowForm((v) => !v); setNewSecret(null); }}
          >
            <Plus size={16} /> Add endpoint
          </button>
        }
      />

      {newSecret && (
        <SecretCallout secret={newSecret} onDismiss={() => setNewSecret(null)} />
      )}

      {showForm && (
        <form
          className="card p-4 mb-4 flex flex-wrap items-end gap-3"
          onSubmit={(e) => { e.preventDefault(); create.mutate(); }}
        >
          <div className="flex-1 min-w-52">
            <label htmlFor="wh-url" className="label">Endpoint URL</label>
            <input
              id="wh-url"
              className="input w-full"
              type="url"
              placeholder="https://example.com/hooks/sellright"
              value={formUrl}
              onChange={(e) => setFormUrl(e.target.value)}
              required
            />
          </div>
          <div className="flex-1 min-w-64">
            <label htmlFor="wh-topics" className="label">
              Topics{' '}
              <span className="text-gray-400 font-normal">
                (comma-separated — e.g. <code className="font-mono">order.created,order.paid</code> or <code className="font-mono">*</code>)
              </span>
            </label>
            <input
              id="wh-topics"
              className="input w-full"
              placeholder="order.created, order.paid, *"
              value={formTopics}
              onChange={(e) => setFormTopics(e.target.value)}
              required
            />
            <div className="flex flex-wrap gap-1 mt-1">
              {TOPIC_OPTIONS.map((t) => (
                <button
                  key={t}
                  type="button"
                  className="text-xs px-2 py-0.5 rounded-full border border-gray-200 hover:bg-gray-50 font-mono"
                  onClick={() => {
                    const existing = parseTopics(formTopics);
                    if (!existing.includes(t)) {
                      setFormTopics(existing.length ? `${formTopics.trimEnd().replace(/,\s*$/, '')}, ${t}` : t);
                    }
                  }}
                >
                  {t}
                </button>
              ))}
            </div>
          </div>
          <div className="flex gap-2">
            <button
              className="btn-primary"
              type="submit"
              disabled={!formUrl.trim() || !formTopics.trim() || create.isPending}
            >
              {create.isPending ? <Spinner className="text-white" /> : 'Save'}
            </button>
            <button
              className="btn-ghost"
              type="button"
              onClick={() => { setShowForm(false); setFormUrl(''); setFormTopics(''); }}
            >
              Cancel
            </button>
          </div>
          {create.error && (
            <div className="w-full">
              <ErrorNote message={(create.error as Error).message} />
            </div>
          )}
        </form>
      )}

      <div className="card overflow-hidden">
        {isLoading ? (
          <Loading />
        ) : error ? (
          <ErrorNote message={(error as Error).message} />
        ) : !data || data.items.length === 0 ? (
          <EmptyState
            title="No webhook endpoints"
            hint="Add an endpoint to start receiving event notifications."
          />
        ) : (
          <table className="w-full">
            <thead>
              <tr>
                <th className="th">URL</th>
                <th className="th">Topics</th>
                <th className="th">Status</th>
                <th className="th"></th>
              </tr>
            </thead>
            <tbody>
              {data.items.map((w) => (
                <tr key={w.id} className="border-t border-gray-100">
                  <td className="td font-mono text-sm break-all max-w-xs">{w.url}</td>
                  <td className="td">
                    <div className="flex flex-wrap gap-1">
                      {w.topics.map((t) => (
                        <span
                          key={t}
                          className="inline-flex items-center rounded-full px-2 py-0.5 text-xs font-mono ring-1 ring-inset bg-gray-50 text-gray-600 ring-gray-500/20"
                        >
                          {t}
                        </span>
                      ))}
                    </div>
                  </td>
                  <td className="td">
                    <button
                      onClick={async () => { if (!w.enabled || await confirm({ title: 'Disable this webhook endpoint?', description: `${w.url} gets no more events until you enable it again.`, confirmLabel: 'Disable' })) toggle.mutate(w); }}
                      disabled={toggle.isPending}
                      title={w.enabled ? 'Click to disable' : 'Click to enable'}
                      aria-label={`Webhook ${w.url}: ${w.enabled ? 'enabled' : 'disabled'}. Click to ${w.enabled ? 'disable' : 'enable'}`}
                      aria-pressed={w.enabled}
                    >
                      <Badge value={w.enabled ? 'active' : 'draft'} />
                    </button>
                  </td>
                  <td className="td text-right">
                    <button
                      className="text-gray-300 hover:text-danger"
                      disabled={del.isPending}
                      onClick={async () => {
                        if (await confirm({ title: 'Delete this webhook endpoint?', description: w.url, tone: 'danger', confirmLabel: 'Delete' })) del.mutate(w.id);
                      }}
                      title="Delete endpoint"
                      aria-label={`Delete webhook endpoint ${w.url}`}
                    >
                      <Trash2 size={15} />
                    </button>
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
    </>
  );
}
