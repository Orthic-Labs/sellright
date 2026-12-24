/** What every admin screen knows about a failed request: one decoder for all of them, signed in or not. */

export class ApiError extends Error {
  /** Stable machine code from the structured error envelope (e.g. PREVIEW_STALE), when present. */
  public code?: string;
  /** The request field the server refused, when it named one. */
  public param?: string;
  /** The server's id for this request, to quote when asking for help. */
  public requestId?: string;
  /** Seconds the server asked to wait (`Retry-After`), when it said so. */
  public retryAfter?: number;
  /** The parsed JSON error body (sibling fields such as `grandTotal` on a stale preview). */
  public body?: Record<string, unknown>;
  constructor(public status: number, message: string) { super(message); }
}

export const MSG_UNAVAILABLE = 'The server is unavailable. Try again in a moment.';
export const MSG_OFFLINE = 'You appear to be offline.';

const record = (v: unknown): Record<string, unknown> | null => (v && typeof v === 'object' && !Array.isArray(v) ? v as Record<string, unknown> : null);
const text = (v: unknown): string | undefined => (typeof v === 'string' && v.trim() ? v : undefined);

/** `Retry-After` is a number of seconds or an HTTP date. Null when absent or unreadable. */
export function parseRetryAfter(value: string | null | undefined, now = Date.now()): number | null {
  const raw = value?.trim();
  if (!raw) return null;
  if (/^\d+$/.test(raw)) return Number(raw);
  const at = Date.parse(raw);
  return Number.isNaN(at) ? null : Math.max(0, Math.ceil((at - now) / 1000));
}

/** "in 40 seconds", "in 2 minutes"; "in a few minutes" when the server gave no time. */
export function waitPhrase(seconds: number | undefined): string {
  if (seconds === undefined) return 'in a few minutes';
  if (seconds < 90) return `in ${Math.max(1, seconds)} second${seconds > 1 ? 's' : ''}`;
  return `in ${Math.ceil(seconds / 60)} minutes`;
}

/** A refused input on some public routes (the claim among them) is `{ name: 'ZodError', message: '<the issues, as JSON>' }`.
 *  The first issue says which field and why; the JSON itself is never something to show. */
function firstIssue(nested: Record<string, unknown> | null): { message: string; param?: string } | null {
  if (nested?.name !== 'ZodError') return null;
  let issue: Record<string, unknown> | null = null;
  try { issue = record((JSON.parse(String(nested.message)) as unknown[])[0]); } catch { /* said in general below */ }
  const path = Array.isArray(issue?.path) ? issue.path.join('.') : '';
  return { message: text(issue?.message) ?? 'The server did not accept what was sent.', param: path || undefined };
}

/** The API returns `{ error: { code, message, param, requestId } }` (older routes: `{ error: string }`). */
export function apiError(status: number, body: unknown, fallback: string, retryAfter?: number | null): ApiError {
  const json = record(body);
  const nested = record(json?.error);
  const issue = firstIssue(nested);
  const err = new ApiError(status, text(json?.error) ?? issue?.message ?? text(nested?.message) ?? fallback);
  err.code = text(nested?.code);
  err.param = issue?.param ?? text(nested?.param);
  err.requestId = text(nested?.requestId);
  if (retryAfter !== null) err.retryAfter = retryAfter;
  err.body = json ?? undefined;
  return err;
}

/** The JSON of a good answer, or a thrown ApiError. A body that is not JSON (a proxy's HTML page during a deploy) is
 *  "unavailable", never a parser error. */
export async function readReply<T>(res: Response, fallback = `HTTP ${res.status}`): Promise<T> {
  const retryAfter = parseRetryAfter(res.headers?.get('retry-after'));
  let raw: string;
  try { raw = await res.text(); } catch { throw apiError(res.status || 0, null, MSG_UNAVAILABLE, retryAfter); }
  let json: unknown;
  try { json = raw ? JSON.parse(raw) : {}; } catch { throw apiError(res.status, null, MSG_UNAVAILABLE, retryAfter); }
  // A proxy in front of a stopped server answers 502, 503 or 504 with nothing to read: that is "unavailable" too.
  const gateway = res.status >= 502 && res.status <= 504;
  if (!res.ok) throw apiError(res.status, json, gateway ? MSG_UNAVAILABLE : fallback, retryAfter);
  return json as T;
}

/** No answer at all: offline, or the server cannot be reached. A deliberate abort keeps its own error. */
export function networkError(e: unknown): unknown {
  if ((e as { name?: string } | null)?.name === 'AbortError') return e;
  return new ApiError(0, typeof navigator !== 'undefined' && navigator.onLine === false ? MSG_OFFLINE : MSG_UNAVAILABLE);
}

/** True when the request says nothing about the caller: no answer, a server failure, a rate limit or an unreadable body. */
export function isOutage(e: unknown): boolean {
  if (!(e instanceof ApiError)) return true;
  return e.status === 0 || e.status === 408 || e.status === 429 || e.status >= 500 || e.message === MSG_UNAVAILABLE;
}
