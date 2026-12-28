import { useEffect, useRef, useState } from 'react';
import { Link } from 'react-router-dom';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { ArrowRight, Download } from 'lucide-react';
import { api, ApiError, type Checklist, type RecoveryKit } from '../api';
import { useAuth } from '../auth';
import { GROUPS, checklistLines, failingChecks, type ChecklistLine } from '../lib/checklist';
import { dateTime } from '../lib/format';
import { isPortfolio } from '../lib/portfolio';
import { useToast } from './Toast';
import { Badge, ErrorState, InlineAlert, Loading, Spinner } from './ui';
import { StepUpDialog } from './StepUpDialog';
import { StorefrontPreview } from './StorefrontPreview';

const STEP_UP_REQUIRED_MESSAGE = 'step_up_required';

/**
 * Setup checklist and the Publish action, on the dashboard of a store that is not published. The server decides every
 * line and what publishing needs; this only shows it, and asks again when publishing is refused.
 */
export default function SetupChecklist() {
  const { me, store, refresh } = useAuth();
  const noun = isPortfolio(store) ? 'site' : 'store';
  const toast = useToast();
  const qc = useQueryClient();
  const key = ['system-checklist', store?.slug];
  const [showStepUp, setShowStepUp] = useState(false);
  const refused = useRef<HTMLDivElement>(null);

  const { data, isLoading, error, refetch } = useQuery({ queryKey: key, queryFn: () => api.get<Checklist>('/system/checklist') });

  const confirmOffsite = useMutation({
    mutationFn: (confirmed: boolean) => api.patch('/system/checklist/offsite-backup-confirmed', { confirmed }),
    onSuccess: () => qc.invalidateQueries({ queryKey: key }),
    onError: (e) => toast.error('Backup confirmation not saved', (e as Error).message),
  });

  const downloadKit = useMutation({
    mutationFn: () => api.get<RecoveryKit>('/system/recovery-kit'),
    onSuccess: (kit) => {
      const blob = new Blob([JSON.stringify(kit, null, 2)], { type: 'application/json' });
      const url = URL.createObjectURL(blob);
      const a = document.createElement('a');
      a.href = url; a.download = 'recovery-kit.json'; document.body.appendChild(a); a.click(); a.remove();
      URL.revokeObjectURL(url);
      void qc.invalidateQueries({ queryKey: key });
      toast.success('Recovery kit downloaded — store it offline, away from this server.');
    },
    onError: (e) => {
      // 403 + this exact message means "installation admin, but no recent
      // step-up" — prompt for it instead of showing a generic failure toast.
      if (e instanceof ApiError && e.status === 403 && e.message === STEP_UP_REQUIRED_MESSAGE) {
        setShowStepUp(true);
        return;
      }
      toast.error('Could not download recovery kit', (e as Error).message);
    },
  });

  const publish = useMutation({
    mutationFn: () => api.patch<{ published: boolean }>('/settings/publish', { published: true }),
    onSuccess: async () => {
      toast.success(noun === 'site' ? 'Site published' : 'Store published');
      // The dashboard's own answer says whether to show this checklist.
      await Promise.all([refresh(), qc.invalidateQueries({ queryKey: ['dashboard', store?.slug] })]);
    },
    onError: () => { void qc.invalidateQueries({ queryKey: key }); },
  });
  useEffect(() => { if (publish.isError) refused.current?.focus(); }, [publish.isError, publish.failureReason]);

  if (isLoading) return <div className="panel p-6 mb-6"><Loading label="Checking what is set up" /></div>;
  if (!data) return <div className="panel mb-6"><ErrorState title="Could not load the setup checklist" message={(error as Error | null)?.message ?? 'The server sent no checklist.'} onRetry={() => void refetch()} /></div>;

  const lines = checklistLines(data);
  const required = lines.filter((l) => l.requirement === 'required');
  const failing = failingChecks(publish.error);
  const blocked = failing?.map((k) => lines.find((l) => l.key === k) ?? k);

  const action = (l: ChecklistLine) => {
    if (l.key === 'recoveryKit') {
      return me?.isInstallationAdmin ? (
        <button type="button" className="btn-ghost btn-sm" disabled={downloadKit.isPending} onClick={() => downloadKit.mutate()}>
          {downloadKit.isPending ? <Spinner /> : <Download size={12} aria-hidden="true" />} {l.ok ? 'Download recovery kit again' : 'Download recovery kit'}
        </button>
      ) : <span className="text-xs text-gray-500">Installation admin only</span>;
    }
    if (l.key === 'offSiteBackup') {
      return (
        <label className="flex items-center gap-1.5 text-xs text-gray-600">
          <input type="checkbox" checked={l.ok} disabled={confirmOffsite.isPending} onChange={(e) => confirmOffsite.mutate(e.target.checked)} />
          I have an off-site backup
        </label>
      );
    }
    return l.action && <Link to={l.action.to} className="text-xs text-brand hover:underline inline-flex items-center gap-1">{l.action.label} <ArrowRight size={11} aria-hidden="true" /></Link>;
  };

  return (
    <section className="panel p-6 mb-6" aria-labelledby="setup-checklist">
      <div className="flex flex-wrap items-center justify-between gap-3">
        <div className="min-w-0">
          <h2 id="setup-checklist" className="text-sm font-semibold">Your site is not public yet</h2>
          <p className="mt-0.5 text-sm text-gray-500">Only you can see it until you publish it. {required.filter((l) => l.ok).length} of {required.length} required checks done.</p>
        </div>
        <button className="btn-primary" disabled={publish.isPending} onClick={() => publish.mutate()}>
          {publish.isPending ? <><Spinner /> Publishing…</> : noun === 'site' ? 'Publish site' : 'Publish store'}
        </button>
      </div>
      <div ref={refused} tabIndex={-1} className="focus:outline-hidden">
        {publish.isError && (
          <div className="mt-4">
            <InlineAlert tone="critical" title="Not published">
              {!blocked?.length ? sentence((publish.error as Error).message) : (
                <>
                  Finish {blocked.length === 1 ? 'this' : 'these'} first:
                  <ul className="mt-1 stack-y-1">
                    {blocked.map((l) => typeof l === 'string' ? <li key={l}>{l}</li> : (
                      <li key={l.key}><strong>{l.label}</strong>: {sentence(l.detail)} {l.action && <Link className="underline" to={l.action.to}>{l.action.label}</Link>}</li>
                    ))}
                  </ul>
                </>
              )}
            </InlineAlert>
          </div>
        )}
      </div>
      <div className="mt-4 max-w-md"><StorefrontPreview /></div>
      {error && <div className="mt-4"><InlineAlert tone="attention" title="This may be out of date">The checklist could not be refreshed. <button type="button" className="underline" onClick={() => void refetch()}>Try again</button></InlineAlert></div>}
      {GROUPS.map(({ requirement, title }) => {
        const items = lines.filter((l) => l.requirement === requirement);
        return items.length === 0 ? null : (
          <div key={requirement} className="mt-5">
            <h3 className="text-xs font-semibold text-gray-600">{title}</h3>
            <ul className="mt-1 rule-y rule-gray-100">
              {items.map((l) => (
                <li key={l.key} className="flex flex-wrap items-center justify-between gap-x-4 gap-y-1.5 py-2.5 text-sm">
                  <div className="min-w-0 flex-1 basis-64">
                    <span className="font-medium mr-2">{l.label}</span><Badge value={l.status} tone={l.tone} />
                    <p className="mt-0.5 text-xs text-gray-500">{sentence(l.detail)}{l.checkedAt && ` Checked ${dateTime(l.checkedAt)}.`}</p>
                  </div>
                  <div className="shrink-0">{action(l)}</div>
                </li>
              ))}
            </ul>
          </div>
        );
      })}
      {showStepUp && (
        <StepUpDialog
          description="The recovery kit contains your master key. Confirm it's you to continue."
          onCancel={() => setShowStepUp(false)}
          onVerified={() => { setShowStepUp(false); downloadKit.mutate(); }}
        />
      )}
    </section>
  );
}

const sentence = (s: string) => `${s.charAt(0).toUpperCase()}${s.slice(1).replace(/([^.!?])$/, '$1.')}`;
