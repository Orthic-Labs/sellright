/**
 * A shop that is closed to this visitor shows one shell instead of the storefront: `maintenance` (the API is mid update, 503)
 * or `unpublished` (not open yet and no preview token, 404). Maintenance wins: it is temporary whether or not the shop is open.
 */
export type ClosedReason = 'maintenance' | 'unpublished';

export const closedReason = (maintenance: boolean, notPublished: boolean): ClosedReason | null =>
	maintenance ? 'maintenance' : notPublished ? 'unpublished' : null;

/** Document titles of the two shells. They name no store: a closed shop's identity is not known to an outside visitor. */
export const CLOSED_TITLE: Record<ClosedReason, string> = { maintenance: 'Back soon', unpublished: 'Not open yet' };
