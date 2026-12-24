import { useCallback, useEffect, useState } from 'react';
import { networkError, readReply } from './api-error';

/** checking: no answer yet. unclaimed: no owner exists, only the claim screen applies. claimed: the normal app.
 *  unavailable: the server did not answer the question, which says nothing about either. */
export type InstallStatus = 'checking' | 'unclaimed' | 'claimed' | 'unavailable';

/** GET /v1/setup/status answers 200 while unclaimed. Any refusal (404 once claimed, 401/403 from a front door that closes
 *  the installation routes) means the normal app; a server failure, a rate limit or an unreadable body means neither. */
export async function readInstallStatus(): Promise<Exclude<InstallStatus, 'checking'>> {
  try {
    const res = await fetch('/v1/setup/status', { credentials: 'include' });
    if (res.status === 429 || res.status === 408 || res.status >= 500) return 'unavailable';
    if (res.status !== 200) return 'claimed';
    await readReply(res);
    return 'unclaimed';
  } catch { return 'unavailable'; }
}

export function useInstallStatus(): { status: InstallStatus; retry: () => void } {
  const [status, setStatus] = useState<InstallStatus>('checking');
  const [attempt, setAttempt] = useState(0);
  useEffect(() => {
    let current = true;
    void readInstallStatus().then((s) => { if (current) setStatus(s); });
    return () => { current = false; };
  }, [attempt]);
  const retry = useCallback(() => { setStatus('checking'); setAttempt((n) => n + 1); }, []);
  return { status, retry };
}

export interface Claim { token: string; name: string; email: string; password: string }

/** Creates the owner account. Public: the claim link is the only credential, and a refusal never moves the visitor. */
export async function claimInstall(claim: Claim): Promise<{ storeSlug?: string }> {
  const res = await fetch('/v1/setup/claim', {
    method: 'POST', headers: { 'content-type': 'application/json' }, credentials: 'include', body: JSON.stringify(claim),
  }).catch((e: unknown) => { throw networkError(e); });
  return readReply(res);
}
