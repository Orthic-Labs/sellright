import { useState } from 'react';
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { api } from '../api';
import { useAuth } from '../auth';
import { Loading, ErrorNote, PageHeader, EmptyState, Badge, Spinner, Pagination } from '../components/ui';
import { date, money } from '../lib/format';
import { useToast } from '../components/Toast';
import { ConfirmDialog } from '../components/ConfirmDialog';

interface ReturnRequest {
  id: string;
  status: 'requested' | 'approved' | 'rejected' | 'received' | 'refunded';
  reason: string | null;
  orderCode: string;
  createdAt: string;
  /** Not sent by the list endpoint today; shown in the confirm step only when present. */
  refundAmount?: number | null;
}

interface ApproveState {
  id: string;
  restock: boolean;
}

interface DeclineState {
  id: string;
  orderCode: string;
  reason: string;
  notify: boolean;
}

export default function ReturnsPage() {
  const { store } = useAuth();
  const qc = useQueryClient();
  const toast = useToast();
  const cur = store?.currency ?? 'USD';

  const [approving, setApproving] = useState<ApproveState | null>(null);
  const [declining, setDeclining] = useState<DeclineState | null>(null);
  const [approveError, setApproveError] = useState<string | null>(null);
  const [declineError, setDeclineError] = useState<string | null>(null);

  const [page, setPage] = useState(1);
  const { data, isLoading, error } = useQuery({
    queryKey: ['returns', store?.slug, page],
    queryFn: () => api.get<{ items: ReturnRequest[]; total: number; page: number; pageSize: number }>(`/returns?page=${page}`),
  });
  const invalidate = () => qc.invalidateQueries({ queryKey: ['returns', store?.slug] });

  const approve = useMutation({
    mutationFn: (s: ApproveState) =>
      api.post<{ id: string; refunded: number; state: string }>(`/returns/${s.id}/approve`, { restock: s.restock }),
    onSuccess: (d) => {
      setApproving(null);
      setApproveError(null);
      invalidate();
      toast.success('Return approved', typeof d?.refunded === 'number' ? `Refund of ${money(d.refunded, cur)} reserved.` : undefined);
    },
    onError: (e: Error) => { setApproveError(e.message); toast.error('Could not approve return', e.message); },
  });

  const decline = useMutation({
    mutationFn: (d: DeclineState) => api.post<{ id: string }>(`/returns/${d.id}/reject`, { reason: d.reason, notify: d.notify }),
    onSuccess: (_, d) => {
      setDeclining(null);
      setDeclineError(null);
      invalidate();
      toast.success('Return declined', d.notify ? 'The customer gets an email.' : undefined);
    },
    onError: (e: Error) => { setDeclineError(e.message); toast.error('Could not decline return', e.message); },
  });

  return (
    <>
      <PageHeader
        title="Returns"
        subtitle="Review and action customer return requests."
      />

      {approveError && (
        <div className="mb-4">
          <ErrorNote message={approveError} />
        </div>
      )}
      <div className="card overflow-hidden">
        {isLoading ? (
          <Loading />
        ) : error ? (
          <ErrorNote message={(error as Error).message} />
        ) : !data || data.items.length === 0 ? (
          <EmptyState title="No return requests" hint="Customer return requests will appear here." />
        ) : (
          <table className="w-full">
            <thead>
              <tr>
                <th className="th">Order</th>
                <th className="th">Status</th>
                <th className="th">Reason</th>
                <th className="th">Requested</th>
                <th className="th"></th>
              </tr>
            </thead>
            <tbody>
              {data.items.map((r) => (
                <tr key={r.id} className="border-t border-gray-100">
                  <td className="td font-mono font-medium">{r.orderCode}</td>
                  <td className="td">
                    <Badge value={r.status} />
                  </td>
                  <td className="td text-gray-500 max-w-xs truncate">{r.reason ?? '—'}</td>
                  <td className="td text-gray-500">{date(r.createdAt)}</td>
                  <td className="td">
                    {r.status === 'requested' && (
                      <div className="flex items-center gap-2 justify-end">
                        {approving?.id === r.id ? (
                          <div className="flex items-center gap-2">
                            <span className="text-sm text-gray-600">
                              Approve return for <span className="font-mono">{r.orderCode}</span>
                              {typeof r.refundAmount === 'number' ? <> and refund {money(r.refundAmount, cur)}</> : null}?
                            </span>
                            <label className="flex items-center gap-1.5 text-sm text-gray-600 cursor-pointer">
                              <input
                                type="checkbox"
                                className="rounded-sm border-gray-300"
                                checked={approving.restock}
                                onChange={(e) =>
                                  setApproving({ id: r.id, restock: e.target.checked })
                                }
                              />
                              Restock
                            </label>
                            <button
                              className="btn-primary text-xs py-1 px-2"
                              disabled={approve.isPending}
                              onClick={() => approve.mutate(approving)}
                            >
                              {approve.isPending ? <Spinner className="text-white" /> : 'Confirm'}
                            </button>
                            <button
                              className="btn-ghost text-xs py-1 px-2"
                              onClick={() => { setApproving(null); setApproveError(null); }}
                            >
                              Cancel
                            </button>
                          </div>
                        ) : (
                          <>
                            <button
                              className="btn-primary text-xs py-1 px-2"
                              onClick={() => { setApproving({ id: r.id, restock: false }); }}
                            >
                              Approve
                            </button>
                            <button
                              className="btn-danger text-xs py-1 px-2"
                              onClick={() => { setDeclining({ id: r.id, orderCode: r.orderCode, reason: '', notify: true }); setDeclineError(null); setApproving(null); }}
                            >
                              Decline
                            </button>
                          </>
                        )}
                      </div>
                    )}
                  </td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </div>
      {data && <Pagination page={page} total={data.total} pageSize={data.pageSize} onPage={setPage} />}

      <ConfirmDialog
        open={!!declining}
        title={`Decline the return for ${declining?.orderCode ?? ''}?`}
        description="The items stay with the customer and nothing is refunded."
        confirmLabel={decline.isPending ? 'Declining…' : 'Decline return'}
        tone="danger"
        loading={decline.isPending}
        onConfirm={() => { if (declining) decline.mutate(declining); }}
        onCancel={() => { setDeclining(null); setDeclineError(null); }}
      >
        {declining && (
          <>
            {declineError && <ErrorNote message={declineError} />}
            <label className="flex items-center gap-2 text-sm text-gray-600 cursor-pointer">
              <input
                type="checkbox"
                className="rounded-sm border-gray-300"
                checked={declining.notify}
                onChange={(e) => setDeclining({ ...declining, notify: e.target.checked })}
              />
              Email the customer
            </label>
            <label className="block text-sm text-gray-600">
              Reason (optional)
              <textarea
                className="input mt-1 w-full"
                rows={3}
                maxLength={1000}
                value={declining.reason}
                placeholder="For example: the item shows signs of wear."
                onChange={(e) => setDeclining({ ...declining, reason: e.target.value })}
              />
              <span className="mt-1 block text-xs text-gray-400">
                {declining.notify ? 'The customer reads this in the email.' : 'Kept in the activity log only.'}
              </span>
            </label>
          </>
        )}
      </ConfirmDialog>
    </>
  );
}
