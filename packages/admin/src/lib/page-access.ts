import type { StoreAccess } from '../api';

/** Pages where only owners and managers may change anything. */
const MANAGERS = new Set(['/settings/payments', '/settings/email', '/settings/storage', '/settings/cloudflare', '/staff', '/webhooks']);
/** Pages the server refuses without this permission, which staff can be granted. */
const NEEDS: Record<string, string> = { '/account-credit': 'account_credit' };

/** Whether the menu and the quick search offer this page to the member (#646). The server decides what they may do there. */
export function offered(to: string, store: Pick<StoreAccess, 'role' | 'permissions'> | null | undefined): boolean {
  if (store?.role === 'owner' || store?.role === 'manager') return true;
  if (MANAGERS.has(to)) return false;
  return !(to in NEEDS) || store?.permissions?.[NEEDS[to]!] === true;
}
