import { useEffect, useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { api, assetUrl, uploadAsset } from '../api';
import { useToast } from '../components/Toast';
import { ErrorState, Field, FormSection, InlineAlert, Loading, PageHeader, Spinner } from '../components/ui';

type Config = { endpoint: string; region: string; bucket: string; accessKeyId: string; verifiedAt?: string };
type Status = { config: Config | null; secretConfigured: boolean; watermark: { assetId: string; path: string } | null };

/** What lets a browser on this admin's address send files to the bucket. */
const corsRule = () => JSON.stringify([{ AllowedOrigins: [window.location.origin], AllowedMethods: ['PUT'], AllowedHeaders: ['content-type'], MaxAgeSeconds: 3600 }], null, 2);

type Wrong = { assetId: string; path: string; name: string; reason: 'missing' | 'size' | 'other-bucket' };
const REASON = { missing: 'not in the bucket', size: 'has another size than when it was uploaded', 'other-bucket': 'in a bucket that is no longer connected' };

/** Asks for the originals of all pictures, 100 at a time. */
async function checkOriginals(): Promise<{ checked: number; wrong: Wrong[] }> {
  const all = { checked: 0, wrong: [] as Wrong[] };
  for (let after: string | null = null; ;) {
    const part: { checked: number; wrong: Wrong[]; next: string | null } = await api.post('/assets/originals/check', { after });
    all.checked += part.checked;
    all.wrong.push(...part.wrong);
    if (!part.next) return all;
    after = part.next;
  }
}

const EMPTY = { endpoint: '', region: 'auto', bucket: '', accessKeyId: '', secret: '' };
const same = (a: typeof EMPTY, b: Config | null | undefined) => !!b && !a.secret && a.endpoint === b.endpoint && a.region === b.region && a.bucket === b.bucket && a.accessKeyId === b.accessKeyId;

export default function StorageSettingsPage() {
  return (
    <>
      <PageHeader title="Picture storage" subtitle="A private bucket for the original files of your pictures: Cloudflare R2, Amazon S3 or another S3-compatible service." />
      <PictureStorage />
    </>
  );
}

/** The bucket and what goes with it. `setup`: only what the first setup needs, in one column. */
export function PictureStorage({ setup = false }: { setup?: boolean }) {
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

  const mark = useMutation({
    mutationFn: async (file: File | null) => api.put('/storage/watermark', { assetId: file ? (await uploadAsset(file, 'Watermark')).id : null }),
    onSuccess: (_, file) => { qc.invalidateQueries({ queryKey: key }); toast.success(file ? 'Watermark saved' : 'Watermark removed'); },
    onError: (e) => toast.error('The watermark was not changed', (e as Error).message),
  });

  const check = useMutation({ mutationFn: checkOriginals, onError: (e) => toast.error('The check could not finish', (e as Error).message) });

  if (isLoading) return <Loading />;
  if (error) return <ErrorState title="Couldn't load storage settings" message={(error as Error).message} onRetry={() => qc.invalidateQueries({ queryKey: key })} />;
  if (!data) return null;
  const saved = same(form, data.config);

  return (
      <div className="stack-y-4">
      <FormSection title={setup ? 'A private bucket for your originals' : 'Bucket'} description="Use a bucket of its own, with public access switched off, and an access key that may read, write and delete objects in that bucket only.">
        <div className={`grid grid-cols-1 gap-3 ${setup ? '' : 'sm:grid-cols-2'}`}>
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
      {!setup && data.config?.verifiedAt && (
        <FormSection title="Watermark" description="Put on new gallery pictures, low in the middle. Originals and versions of up to 640 pixels stay clean, and pictures that are already there do not change. Use a PNG or WebP with a transparent background.">
          {data.watermark && <img src={assetUrl(data.watermark.path) ?? undefined} alt="Your watermark" className="mb-3 max-h-24 max-w-full rounded-md bg-gray-500 p-3" />}
          <div className="flex items-center gap-2">
            <label className="btn-secondary cursor-pointer focus-within:ring-2">
              {mark.isPending ? <Spinner /> : data.watermark ? 'Replace' : 'Choose a file'}
              <input type="file" accept="image/png,image/webp" className="sr-only" disabled={mark.isPending} aria-label="Choose a watermark" onChange={(e) => { const file = e.target.files?.[0]; e.currentTarget.value = ''; if (file) mark.mutate(file); }} />
            </label>
            {data.watermark && <button type="button" className="btn-ghost" disabled={mark.isPending} onClick={() => mark.mutate(null)}>Remove</button>}
          </div>
        </FormSection>
      )}
      {!setup && data.config?.verifiedAt && (
        <FormSection title="Check originals" description="Looks up every original in the bucket. Your store's backup does not contain them, so keep a second copy yourself.">
          <button type="button" className="btn-secondary" disabled={check.isPending} onClick={() => check.mutate()}>{check.isPending ? <Spinner /> : 'Check now'}</button>
          {check.data && !check.isPending && (
            <div className="mt-3" role="status">
              {check.data.wrong.length === 0
                ? <InlineAlert tone="positive">{check.data.checked === 0 ? 'No picture has an original in the bucket yet.' : `All ${check.data.checked} originals are there.`}</InlineAlert>
                : <InlineAlert tone="attention">{check.data.wrong.length} of {check.data.checked} originals need a look.</InlineAlert>}
              <ul className="mt-2 text-sm">{check.data.wrong.slice(0, 100).map((w) => <li key={w.assetId}><b>{w.name || w.path}</b>: {REASON[w.reason]}</li>)}</ul>
            </div>
          )}
        </FormSection>
      )}
      </div>
  );
}
