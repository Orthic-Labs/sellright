import { useEffect, useState } from 'react';
import { useQuery, useMutation, useQueryClient } from '@tanstack/react-query';
import { useParams, Link, useNavigate } from 'react-router-dom';
import { ArrowLeft, BadgeCheck, Pencil } from 'lucide-react';
import { api, type CustomerDetail } from '../api';
import { useAuth } from '../auth';
import { useToast } from '../components/Toast';
import { money, date, dateTime } from '../lib/format';
import { CustomerLoyalty } from '../components/CustomerLoyalty';
import { CustomerVerification } from '../components/CustomerVerification';
import { PageHeader, StatusBadge, FormSection, InlineAlert, ErrorState, Loading, Field, Spinner, EmptyState, KpiCard } from '../components/ui';

export default function CustomerDetailPage() {
  const { id = '' } = useParams();
  const { store } = useAuth();
  const nav = useNavigate();
  const qc = useQueryClient();
  const toast = useToast();
  const cur = store?.currency ?? 'USD';

  const { data: c, isLoading, error } = useQuery({
    queryKey: ['customer', store?.slug, id],
    queryFn: () => api.get<CustomerDetail>(`/customers/${id}`),
  });
  const { data: subs } = useQuery({
    queryKey: ['customer-subs', store?.slug, id],
    queryFn: () => api.get<{ items: { id: string; status: string; priceId: string | null; currentPeriodEnd: string | null; cancelAtPeriodEnd: boolean }[] }>(`/subscriptions?customerId=${id}`),
  });
  // V50: loyalty + verification are children that only mount after the customer loads; start their reads now (same keys
  // and fetchers as the components, so they find them in the cache) instead of after the customer round-trip.
  useEffect(() => {
    if (!id) return;
    void qc.prefetchQuery({ queryKey: ['customer-loyalty', store?.slug, id], queryFn: () => api.get(`/customers/${id}/loyalty`) });
    void qc.prefetchQuery({ queryKey: ['customer-verification', store?.slug, id], queryFn: () => api.get(`/customers/${id}/verification`) });
  }, [qc, store?.slug, id]);
  const [edit, setEdit] = useState<{ firstName: string; lastName: string; phone: string; tags: string; tagsLoaded: string | null; was: { firstName: string; lastName: string; phone: string } } | null>(null);
  const save = useMutation({
    // Only what was changed is sent, so that a change someone else made meanwhile stays. Tags are only sent when the field was loaded from the API AND edited; an untouched (or never-loaded) field must not
    // reach the PATCH, otherwise a name-only save would overwrite the stored tags.
    mutationFn: () => {
      const e = edit!;
      const body: Record<string, unknown> = {};
      for (const k of ['firstName', 'lastName', 'phone'] as const) if (e[k] !== e.was[k]) body[k] = e[k] || null;
      if (e.tagsLoaded !== null && e.tags !== e.tagsLoaded) body.tags = e.tags ? e.tags.split(',').map((t) => t.trim()).filter(Boolean) : null;
      return Object.keys(body).length ? api.patch(`/customers/${id}`, body) : Promise.resolve(null);
    },
    onSuccess: () => { setEdit(null); qc.invalidateQueries({ queryKey: ['customer', store?.slug, id] }); toast.success('Customer saved'); },
    onError: (e) => toast.error('Save failed', (e as Error).message),
  });

  if (isLoading) return <Loading />;
  if (error) return <ErrorState title="Couldn't load this customer" message={(error as Error).message} onRetry={() => qc.invalidateQueries({ queryKey: ['customer', store?.slug, id] })} />;
  if (!c) return null;

  const name = [c.firstName, c.lastName].filter(Boolean).join(' ') || c.email;

  return (
    <>
      <Link to="/customers" className="inline-flex items-center gap-1.5 text-sm text-gray-500 hover:text-ink mb-3"><ArrowLeft size={15} /> Customers</Link>
      <PageHeader
        title={name}
        subtitle={`${c.email} · joined ${date(c.createdAt)}`}
        actions={
          <div className="flex items-center gap-2">
            {c.emailVerified && <StatusBadge value="active" label="Verified" />}
            <button className="btn-ghost" onClick={() => setEdit({ firstName: c.firstName ?? '', lastName: c.lastName ?? '', phone: c.phone ?? '', was: { firstName: c.firstName ?? '', lastName: c.lastName ?? '', phone: c.phone ?? '' }, tags: c.tags?.join(', ') ?? '', tagsLoaded: Array.isArray(c.tags) ? c.tags.join(', ') : null })}><Pencil size={15} /> Edit</button>
          </div>
        }
      />
      <div className="mb-5 grid grid-cols-2 sm:grid-cols-4 gap-3">
        <KpiCard label="Total spent" value={money(c.spent, cur)} hint={`${c.orderCount} order${c.orderCount === 1 ? '' : 's'}`} />
        <KpiCard label="Orders" value={<span className="tnum">{c.orderCount}</span>} hint="paid + refunded" />
        <KpiCard label="Avg order" value={money(c.orderCount ? Math.round(c.spent / c.orderCount) : 0, cur)} hint="paid + refunded" />
        <KpiCard label="Addresses" value={<span className="tnum">{c.addresses.length}</span>} hint="on file" />
      </div>

      {edit && (
        <FormSection title="Edit profile" description="Name, phone, and tags are visible to the customer on their next visit.">
          <div className="grid grid-cols-2 gap-3">
            <Field label="First name"><input className="input" value={edit.firstName} onChange={(e) => setEdit({ ...edit, firstName: e.target.value })} /></Field>
            <Field label="Last name"><input className="input" value={edit.lastName} onChange={(e) => setEdit({ ...edit, lastName: e.target.value })} /></Field>
          </div>
          <Field label="Phone"><input className="input" value={edit.phone} onChange={(e) => setEdit({ ...edit, phone: e.target.value })} /></Field>
          <Field label="Tags (comma-separated)" hint="Used to segment campaigns and discount rules."><input className="input" value={edit.tags} onChange={(e) => setEdit({ ...edit, tags: e.target.value })} placeholder="vip, wholesale" /></Field>
          {save.error && <InlineAlert tone="critical">{(save.error as Error).message}</InlineAlert>}
          <div className="flex gap-2">
            <button className="btn-primary" disabled={save.isPending} onClick={() => save.mutate()}>{save.isPending ? <Spinner /> : 'Save'}</button>
            <button className="btn-ghost" onClick={() => setEdit(null)}>Cancel</button>
          </div>
        </FormSection>
      )}

      <div className="grid lg:grid-cols-3 gap-5">
        <div className="lg:col-span-2">
          <FormSection title="Order history" description={`${c.orders.length} most recent orders`}>
            {c.orders.length === 0 ? <EmptyState title="No orders yet" hint="Orders placed by this customer will appear here." /> : (
              <table className="w-full">
                <thead><tr><th className="th">Order</th><th className="th">Date</th><th className="th">Status</th><th className="th text-right">Total</th></tr></thead>
                <tbody>
                  {c.orders.map((o) => (
                    <tr key={o.code} className="row-link border-t border-gray-100 first:border-0" onClick={() => nav(`/orders/${encodeURIComponent(o.code)}`)}>
                      <td className="td font-medium">{o.code}</td>
                      <td className="td text-gray-500">{dateTime(o.placedAt ?? o.createdAt)}</td>
                      <td className="td"><StatusBadge value={o.state} /></td>
                      <td className="td text-right font-medium">{money(o.grandTotal, o.currency)}</td>
                    </tr>
                  ))}
                </tbody>
              </table>
            )}
          </FormSection>
        </div>

        <div className="stack-y-5">
          <FormSection title="Contact">
            <div className="text-sm stack-y-1">
              <div><span className="text-gray-500">Email:</span> <span className="font-medium break-all">{c.email}</span></div>
              {c.phone && <div><span className="text-gray-500">Phone:</span> <span className="font-medium">{c.phone}</span></div>}
              <div className="flex items-center gap-1.5"><span className="text-gray-500">Verified:</span> {c.emailVerified ? <span className="text-success inline-flex items-center gap-1"><BadgeCheck size={13} /> Yes</span> : <span className="text-gray-500">No</span>}</div>
              <div><span className="text-gray-500">Joined:</span> <span className="font-medium">{date(c.createdAt)}</span></div>
            </div>
          </FormSection>

          <CustomerLoyalty customerId={id} />

          <CustomerVerification customerId={id} />

          <FormSection title="Subscriptions" description={subs?.items.length ? `${subs.items.length} on file` : 'recurring plans'}>
            {!subs?.items.length ? <EmptyState title="No subscriptions" /> : subs.items.map((sub) => (
              <div key={sub.id} className="text-sm mb-3 last:mb-0 pb-3 last:pb-0 border-b border-gray-100 last:border-0">
                <div className="flex items-center justify-between">
                  <StatusBadge value={sub.status} />
                  {sub.cancelAtPeriodEnd && <span className="text-xs text-warning">cancels at period end</span>}
                </div>
                {sub.priceId && <div className="text-gray-500 mt-1 break-all">{sub.priceId}</div>}
                {sub.currentPeriodEnd && <div className="text-gray-500">renews {date(sub.currentPeriodEnd)}</div>}
              </div>
            ))}
          </FormSection>

          <FormSection title="Addresses" description={`${c.addresses.length} on file`}>
            {c.addresses.length === 0 ? <EmptyState title="No addresses on file" /> : c.addresses.map((a, i) => (
              <div key={i} className="text-sm text-gray-600 mb-3 last:mb-0 pb-3 last:pb-0 border-b border-gray-100 last:border-0">
                {a.fullName && <div className="font-medium text-ink">{a.fullName}</div>}
                <div className="truncate">{[a.line1, a.line2].filter(Boolean).join(', ')}</div>
                <div>{[a.city, a.province, a.postalCode].filter(Boolean).join(' ')}</div>
                <div>{a.country}</div>
              </div>
            ))}
          </FormSection>
        </div>
      </div>
    </>
  );
}
