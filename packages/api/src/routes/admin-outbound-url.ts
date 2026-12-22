import { assertSafeOutboundUrl } from '../security/outbound-url.js';
import { HttpError } from './admin-helpers.js';

const UNRESOLVED = new Set(['ENOTFOUND', 'EAI_AGAIN', 'ENODATA', 'ESERVFAIL', 'ETIMEOUT']);

/** Checks an address an admin typed. One that points into this host's network, or nowhere, is the admin's error with its
 *  reason (400); anything else, such as a broken self-address inventory, stays an error of ours. */
export async function safeUrlFromAdmin(url: string, opts: Parameters<typeof assertSafeOutboundUrl>[1] = {}): Promise<string> {
  try {
    return await assertSafeOutboundUrl(url, opts);
  } catch (e) {
    if (e instanceof Error && e.message.startsWith('Outbound URL')) throw new HttpError(400, e.message);
    if (UNRESOLVED.has(String((e as { code?: unknown } | null)?.code))) throw new HttpError(400, 'Outbound URL host could not be resolved');
    throw e;
  }
}
