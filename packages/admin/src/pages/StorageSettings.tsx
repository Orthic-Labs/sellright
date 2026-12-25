import { useEffect, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api } from '../api';
import { useToast } from '../components/Toast';
import { ErrorState, Field, FormSection, InlineAlert, Loading, PageHeader, Spinner } from '../components/ui';

type Config = { endpoint: string; region: string; bucket: string; accessKeyId: string; verifiedAt?: string };
type Status = { config: Config | null; secretConfigured: boolean };

/** What lets a browser on this admin's address send files to the bucket. */
const corsRule = () => JSON.stringify([{ AllowedOrigins: [window.location.origin], AllowedMethods: ['PUT'], AllowedHeaders: ['content-type'], MaxAgeSeconds: 3600 }], null, 2);

const EMPTY = { endpoint: '', region: 'auto', bucket: '', accessKeyId: '', secret: '' };
const same = (a: typeof EMPTY, b: Config | null | undefined) => !!b && !a.secret && a.endpoint === b.endpoint && a.region === b.region && a.bucket === b.bucket && a.accessKeyId === b.accessKeyId;

export default function StorageSettingsPage() {
  const qc = useQueryClient();
  const toast = useToast();
  const key = ['storage-settings'];
  const { data, isLoading, error } = useQuery({ queryKey: key, queryFn: () => api.get<Status>('/storage/settings') });
  const [form, setForm] = useState(EMPTY);
  const set = (name: keyof typeof EMPTY) => (e: { target: { value: string } }) => setForm((f) => ({ ...f, [name]: e.target.value }));

  useEffect(() => {
    if (data?.config) setForm({ ...EMPTY, endpoint: data.config.endpoint, region: data.config.region, bucket: data.config.bucket, accessKeyId: data.config.accessKeyId });
  }, [data]);

  const save = useMutation({
    mutationFn: () => api.put('/storage/settings', { endpoint: form.endpoint, region: form.region || undefined, bucket: form.bucket, accessKeyId: form.accessKeyId, secretAccessKey: form.secret || undefined }),
    onSuccess: () => { setForm((f) => ({ ...f, secret: '' })); qc.invalidateQueries({ queryKey: key }); toast.success('Storage settings saved'); },
    onError: (e) => toast.error('Save failed', (e as Error).message),
  });
  const test = useMutation({
    mutationFn: () => api.post<{ working: boolean; error?: string }>('/storage/settings/test', {}),
    onSuccess: (r) => { qc.invalidateQueries({ queryKey: key }); if (r.working) toast.success('The connection works'); else toast.error('The connection does not work', r.error ?? ''); },
    onError: (e) => toast.error('The test could not run', (e as Error).message),
  });

  if (isLoading) return <Loading />;
  if (error) return <ErrorState title="Couldn't load storage settings" message={(error as Error).message} onRetry={() => qc.invalidateQueries({ queryKey: key })} />;
  if (!data) return null;
  const saved = same(form, data.config);

  return (
    <>
      <PageHeader title="Picture storage" subtitle="A private bucket for the original files of your pictures: Cloudflare R2, Amazon S3 or another S3-compatible service." />
      <FormSection title="Bucket" description="Use a bucket of its own, with public access switched off, and an access key that may read, write and delete objects in that bucket only.">
        <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
          <Field label="Endpoint" hint="Cloudflare R2: https://<account ID>.r2.cloudflarestorage.com"><input className="input" value={form.endpoint} onChange={set('endpoint')} autoComplete="off" /></Field>
          <Field label="Region" hint="Cloudflare R2: auto"><input className="input" value={form.region} onChange={set('region')} autoComplete="off" /></Field>
          <Field label="Bucket"><input className="input" value={form.bucket} onChange={set('bucket')} autoComplete="off" /></Field>
          <Field label="Access key ID"><input className="input" value={form.accessKeyId} onChange={set('accessKeyId')} autoComplete="off" /></Field>
          <Field label="Secret access key" hint={data.secretConfigured ? 'A key is already saved. Leave blank to keep it.' : undefined}>
            <input className="input" type="password" placeholder={data.secretConfigured ? '••••••••' : ''} value={form.secret} onChange={set('secret')} autoComplete="new-password" />
          </Field>
        </div>
        <div className="mt-3 flex gap-2">
          <button type="button" className="btn-primary" onClick={() => save.mutate()} disabled={save.isPending || !form.endpoint || !form.bucket || !form.accessKeyId}>{save.isPending ? <Spinner className="text-white" /> : 'Save'}</button>
          <button type="button" className="btn-secondary" onClick={() => test.mutate()} disabled={!saved || test.isPending} title={saved ? undefined : 'Save first'}>{test.isPending ? <Spinner /> : 'Test connection'}</button>
        </div>
        {data.config && (
          <div className="mt-3">
            {data.config.verifiedAt
              ? <InlineAlert tone="positive">In use. Tested {new Date(data.config.verifiedAt).toLocaleString()}.</InlineAlert>
              : <InlineAlert tone="attention">Not in use yet: test the connection first. Until then new pictures are stored without their original.</InlineAlert>}
          </div>
        )}
      </FormSection>
      <FormSection title="Uploads from the browser" description="Pictures up to 100 MB go from your browser straight to the bucket, and visitors only get versions of up to 2048 pixels. For that the bucket needs this CORS rule. Cloudflare: the bucket, Settings, CORS policy.">
        <pre className="input overflow-x-auto text-xs" style={{ height: 'auto', whiteSpace: 'pre' }}>{corsRule()}</pre>
      </FormSection>
    </>
  );
}
