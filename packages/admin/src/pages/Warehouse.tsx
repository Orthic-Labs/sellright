import { useQuery } from '@tanstack/react-query';
import { Link } from 'react-router-dom';
import { api } from '../api';
import { useAuth } from '../auth';
import { dateTime } from '../lib/format';
import { Badge, EmptyState, ErrorState, Loading, PageHeader, type BadgeTone } from '../components/ui';

/** #473 warehouse (VeraCore) sync: what did not reach the warehouse, SKUs it does not know, and the last stock pass. */
interface OrderIssue { code: string; placedAt: string | null; problem: string; detail: string | null }
interface StockReport {
  at: string; applied: boolean; checked: number; stopped?: string;
  changes: Array<{ sku: string; onHandFrom: number; onHandTo: number; incomingFrom: number; incomingTo: number }>;
  skuIssues: Array<{ sku: string; problem: 'not_in_warehouse' | 'id_mismatch'; warehouseId?: string }>;
  skipped: Array<{ sku: string; reason: string }>;
}
interface Status { enabled: boolean; stockApplied: boolean; orders: OrderIssue[]; stock: StockReport | null }

const PROBLEM: Record<string, { label: string; tone: BadgeTone; hint: string }> = {
  rejected: { label: 'Rejected by warehouse', tone: 'critical', hint: 'The warehouse refused the order. Fix the cause there, then reset it to resend.' },
  failed: { label: 'Send failed', tone: 'critical', hint: 'No clear answer after repeated tries.' },
  retrying: { label: 'Retrying', tone: 'attention', hint: 'Sends got no clear answer; still retrying.' },
  not_sent: { label: 'Not sent', tone: 'attention', hint: 'Due for over 30 minutes and not at the warehouse yet.' },
  on_hold: { label: 'On hold', tone: 'info', hint: 'Held by a person; the sync skips it.' },
  tracking_refused: { label: 'Tracking refused', tone: 'critical', hint: 'The warehouse shipped it, but this store refused the tracking.' },
};

export default function WarehousePage() {
  const { store } = useAuth();
  const { data, isLoading, error, refetch } = useQuery({ queryKey: ['warehouse', store?.slug], queryFn: () => api.get<Status>('/warehouse') });
  if (isLoading) return <Loading />;
  if (error) return <div className="card overflow-hidden"><ErrorState message={(error as Error).message} onRetry={() => refetch()} /></div>;
  if (!data) return null;
  if (!data.enabled) return (<><PageHeader title="Warehouse" /><div className="card"><EmptyState title="No warehouse sync" hint="This store is not connected to a warehouse." /></div></>);
  const st = data.stock;

  return (
    <>
      <PageHeader title="Warehouse" subtitle={st ? `Stock last checked ${dateTime(st.at)}${data.stockApplied ? '' : ' (compare only, not written)'}` : 'Stock not checked yet'} />

      <section className="card overflow-hidden mb-6" aria-label="Orders not synced">
        <div className="px-4 py-3 border-b border-gray-100"><h2 className="text-sm font-semibold">Orders not synced ({data.orders.length})</h2></div>
        {data.orders.length === 0 ? <EmptyState title="All clear" hint="Every paid order is at the warehouse." /> : (
          <table className="w-full text-sm">
            <thead><tr className="text-left text-xs text-gray-500"><th className="px-4 py-2">Order</th><th className="px-4 py-2">Placed</th><th className="px-4 py-2">Problem</th><th className="px-4 py-2">Detail</th></tr></thead>
            <tbody>
              {data.orders.map((o) => {
                const p = PROBLEM[o.problem] ?? { label: o.problem, tone: 'neutral' as BadgeTone, hint: '' };
                return (
                  <tr key={o.code} className="border-t border-gray-100 align-top">
                    <td className="px-4 py-2 font-medium"><Link to={`/orders/${encodeURIComponent(o.code)}`} className="text-brand hover:underline">{o.code}</Link></td>
                    <td className="px-4 py-2 text-gray-500 whitespace-nowrap">{o.placedAt ? dateTime(o.placedAt) : '—'}</td>
                    <td className="px-4 py-2"><Badge value={o.problem} tone={p.tone} label={p.label} /></td>
                    <td className="px-4 py-2 text-gray-600 break-words max-w-md">{o.detail ? o.detail.slice(0, 240) : p.hint}</td>
                  </tr>
                );
              })}
            </tbody>
          </table>
        )}
      </section>

      <section className="card overflow-hidden mb-6" aria-label="SKUs not matched at the warehouse">
        <div className="px-4 py-3 border-b border-gray-100"><h2 className="text-sm font-semibold">SKUs not matched at the warehouse ({st?.skuIssues.length ?? 0})</h2></div>
        {st?.stopped && <div className="px-4 py-2 text-sm text-danger">Last stock pass stopped: {st.stopped}</div>}
        {!st || st.skuIssues.length === 0 ? <EmptyState title="All clear" hint="Every active SKU is found at the warehouse." /> : (
          <table className="w-full text-sm">
            <thead><tr className="text-left text-xs text-gray-500"><th className="px-4 py-2">SKU here</th><th className="px-4 py-2">Problem</th></tr></thead>
            <tbody>
              {st.skuIssues.map((i) => (
                <tr key={i.sku} className="border-t border-gray-100">
                  <td className="px-4 py-2 font-mono">{i.sku}</td>
                  <td className="px-4 py-2">{i.problem === 'id_mismatch'
                    ? <>Warehouse ID differs: <span className="font-mono bg-gray-100 px-1">"{i.warehouseId}"</span> (extra spaces). Ask the warehouse to fix the ID.</>
                    : 'Not found at the warehouse. Its stock is not synced.'}</td>
                </tr>
              ))}
            </tbody>
          </table>
        )}
      </section>

      {st && (st.changes.length > 0 || st.skipped.length > 0) && (
        <section className="card overflow-hidden mb-6" aria-label="Last stock pass">
          <div className="px-4 py-3 border-b border-gray-100"><h2 className="text-sm font-semibold">Last stock changes{st.applied ? '' : ' (would set)'}</h2></div>
          <table className="w-full text-sm">
            <thead><tr className="text-left text-xs text-gray-500"><th className="px-4 py-2">SKU</th><th className="px-4 py-2">On hand</th><th className="px-4 py-2">Incoming</th></tr></thead>
            <tbody>
              {st.changes.map((c) => (
                <tr key={c.sku} className="border-t border-gray-100">
                  <td className="px-4 py-2 font-mono">{c.sku}</td>
                  <td className="px-4 py-2 tnum">{c.onHandFrom} → {c.onHandTo}</td>
                  <td className="px-4 py-2 tnum">{c.incomingFrom === c.incomingTo ? c.incomingTo : `${c.incomingFrom} → ${c.incomingTo}`}</td>
                </tr>
              ))}
              {st.skipped.map((s) => (
                <tr key={`skip-${s.sku}`} className="border-t border-gray-100 text-gray-500">
                  <td className="px-4 py-2 font-mono">{s.sku}</td><td className="px-4 py-2" colSpan={2}>Skipped: {s.reason}</td>
                </tr>
              ))}
            </tbody>
          </table>
        </section>
      )}
    </>
  );
}
