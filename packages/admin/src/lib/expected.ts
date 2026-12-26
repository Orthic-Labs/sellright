/** The answer to a save over values that somebody else changed after this page loaded them (#647). */
export const CHANGED = 'CHANGED_SINCE_OPENED';

/**
 * A save body that also says what the page loaded for the fields it sends, so the server can refuse to undo somebody else's change.
 * `loaded` is the row or the settings as they were when the form was filled, not a later refetch: that would hide the change.
 */
export function over<T extends object>(body: T, loaded: object | null | undefined): T & { expected?: Record<string, unknown> } {
  if (!loaded) return body;
  const was = loaded as Record<string, unknown>;
  const known = Object.keys(body).filter((k) => k in was);
  return { ...body, expected: Object.fromEntries(known.map((k) => [k, was[k] ?? null])) };
}
