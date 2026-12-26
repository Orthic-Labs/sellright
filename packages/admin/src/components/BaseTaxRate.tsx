import { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from '../api';
import { useAuth } from '../auth';
import { over } from '../lib/expected';
import { parsePercentBps } from '../pages/page-parsers';
import { useToast } from './Toast';
import { ErrorState, Field, FormSection, Loading, Spinner } from './ui';

/** The store's own rate, for orders no country rate covers. */
export function BaseTaxRate() {
  const { store } = useAuth();
  const qc = useQueryClient();
  const toast = useToast();
  const key = ['settings-store', store?.slug];
  const { data, error, refetch } = useQuery({ queryKey: key, queryFn: () => api.get<{ taxRate: number }>('/settings/store') });
  const [rate, setRate] = useState<string | null>(null);
  const [loaded, setLoaded] = useState<object | null>(null); // as the edit began
  const bps = rate === null ? null : parsePercentBps(rate);
  const save = useMutation({
    mutationFn: (taxRate: number) => api.patch('/settings/store', over({ taxRate }, loaded)),
    onSuccess: () => { setRate(null); void qc.invalidateQueries({ queryKey: key }); toast.success('Tax rate saved'); },
    onError: (e) => toast.error('Could not save tax rate', (e as Error).message),
  });
  const canManage = store?.role === 'owner' || store?.role === 'manager';
  return (
    <FormSection title="Base tax rate" description="Used when no country rate below covers the order."
      actions={rate !== null && <>
        <button className="btn-ghost" onClick={() => setRate(null)}>Cancel</button>
        <button className="btn-primary" disabled={save.isPending || bps === null} onClick={() => { if (bps !== null) save.mutate(bps); }}>{save.isPending ? <Spinner className="text-white" /> : 'Save'}</button>
      </>}>
      {error ? <ErrorState title="Could not load the base rate" message={(error as Error).message} onRetry={() => void refetch()} />
        : !data ? <Loading />
        : rate !== null ? (
          <Field label="Tax rate %" hint="A plain percent such as 8 or 8.25." error={rate && bps === null ? 'Enter the rate as a plain percent such as 8 or 8.25 (no commas or symbols).' : null}>
            <input className="input max-w-[10rem] tnum" inputMode="decimal" value={rate} onChange={(e) => setRate(e.target.value)} />
          </Field>
        ) : (
          <div className="flex items-center justify-between gap-4 max-w-md text-sm">
            <span className="font-medium tnum">{(data.taxRate / 100).toFixed(2)}%</span>
            {canManage && <button className="btn-ghost btn-sm" onClick={() => { setLoaded(data); setRate((data.taxRate / 100).toFixed(2)); }}>Edit rate</button>}
          </div>
        )}
    </FormSection>
  );
}
