import { ApiError, isOutage } from './api-error';

/** No answer, a gateway's or a server's failure: the change may have been made. A refusal or a rate limit says it was not. */
export const outcomeUnknown = (e: unknown): boolean => isOutage(e) && !(e instanceof ApiError && e.status === 429);

/** One key per change: the same content sent again after a lost answer keeps its key, so that it counts once. */
export function attempts() {
  let sent = '', key = '';
  return {
    key(content: unknown): string {
      const now = JSON.stringify(content);
      if (now !== sent) { sent = now; key = crypto.randomUUID(); }
      return key;
    },
    /** The change was made: the same content again is a new one. */
    done() { sent = ''; },
  };
}
