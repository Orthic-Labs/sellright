import { ApiError, networkError, readReply } from './lib/api-error';
import { adminHref, isPublicAdminPath } from './lib/base-path';
export { ApiError } from './lib/api-error';

// The session token lives in an httpOnly cookie (set by the API on login) — JS
// can't read it, so XSS can't steal it. We send `credentials: 'include'` so the
// browser attaches it. Mutations echo the non-httpOnly CSRF cookie back in a
// header (double-submit). Only the active store slug is kept, per tab.
const STORE_KEY = 'sr_admin_store';

/** #355: the saved account this tab works as (relayed by this server's hub), or null for this server's own sign-in.
 *  Per tab (sessionStorage), with the hub CSRF token the relay's writes need. */
const HUB_SLOT_KEY = 'sr_hub_slot';
const HUB_CSRF_KEY = 'sr_hub_csrf';
const tabValue = (key: string) => ({
  get(): string | null { try { return sessionStorage.getItem(key); } catch { return null; } },
  set(v: string | null) { try { if (v) sessionStorage.setItem(key, v); else sessionStorage.removeItem(key); } catch { /* storage blocked: stays on this server */ } },
});
/** The store this tab works in. A tab keeps its own: switching stores in another tab must not send this one's changes to the
 *  other store. localStorage only says where the next new tab starts. */
const storeValue = tabValue(STORE_KEY);
export const auth = {
  get store() { return storeValue.get() ?? localStorage.getItem(STORE_KEY); },
  set store(v: string | null) { storeValue.set(v); if (v) localStorage.setItem(STORE_KEY, v); else localStorage.removeItem(STORE_KEY); },
};

const slotValue = tabValue(HUB_SLOT_KEY), hubCsrfValue = tabValue(HUB_CSRF_KEY);
export const hub = {
  get slot() { return slotValue.get(); },
  set slot(v: string | null) { slotValue.set(v); },
  get csrf() { return hubCsrfValue.get(); },
  set csrf(v: string | null) { hubCsrfValue.set(v); },
};

/** The admin API for this tab: this server's, or the hub relay for the active saved account. */
function adminBase(): string {
  const slot = hub.slot;
  return slot ? `/v1/hub/accounts/${slot}/admin` : '/v1/admin';
}

function addCsrf(headers: Record<string, string>): void {
  if (hub.slot) { const t = hub.csrf; if (t) headers['x-hub-csrf'] = t; return; }
  const csrf = readCookie('sr_csrf'); if (csrf) headers['x-csrf-token'] = csrf;
}

function readCookie(name: string): string | null {
  const prefix = `${name}=`;
  const found = document.cookie.split('; ').find((part) => part.startsWith(prefix));
  return found ? decodeURIComponent(found.slice(prefix.length)) : null;
}

/** QA mock builds only (VITE_QA_MOCK=1, `vite --mode qa`) and unit tests: decided at build time, so a production
 *  build drops the mock fixtures entirely instead of shipping them in the entry chunk behind a runtime check. */
const QA_MOCKS = import.meta.env.VITE_QA_MOCK === '1' || import.meta.env.MODE === 'test';
async function qaMock(path: string, qs: URLSearchParams, init?: RequestInit): Promise<{ data: unknown; threw?: string } | null> {
  if (!QA_MOCKS) return null;
  const { maybeMock } = await import('./qa-mocks.js');
  return maybeMock(path, qs, init);
}

/** POSTs that only read (dry runs): QA mode may mock them like GETs. Every writing POST still passes through. */
const READ_ONLY_POSTS = new Set(['/import-tracking/preview']);

const STEP_UP = new Set(['/step-up', '/step-up/passkey/verify']);
async function refusedProof(res: Response): Promise<boolean> {
  const code = await res.clone().json().then((b: { error?: { code?: unknown } }) => b?.error?.code, () => undefined);
  return code === 'INVALID_PASSWORD_OR_2FA_CODE' || code === 'PASSKEY_INVALID';
}

async function req<T>(method: string, path: string, body?: unknown, signal?: AbortSignal, extra?: Record<string, string>): Promise<T> {
  // QA mock short-circuit — gated by VITE_QA_MOCK + ?qa=1 in qa-mocks.ts.
  // Mutations always pass through so we don't accidentally let QA mode write
  // to the real DB. The mock is at the network boundary, NOT inside pages.
  const pathOnly = path.split('?')[0]!;
  if (method === 'GET' || (method === 'POST' && READ_ONLY_POSTS.has(pathOnly))) {
    const qs = new URLSearchParams(path.includes('?') ? path.split('?').pop() || '' : '');
    const mock = await qaMock(pathOnly, qs, { method, body: body === undefined ? undefined : JSON.stringify(body) });
    if (mock) {
      if (mock.threw) throw new ApiError(500, mock.threw);
      return mock.data as T;
    }
  }
  const headers: Record<string, string> = { 'content-type': 'application/json', ...extra };
  if (auth.store) headers['x-store-slug'] = auth.store;
  if (method !== 'GET') addCsrf(headers);
  let res: Response;
  try {
    res = await fetch(`${adminBase()}${path}`, { method, headers, credentials: 'include', body: body === undefined ? undefined : JSON.stringify(body), signal });
  } catch (e) {
    throw networkError(e);
  }
  // A refused password, code or passkey while confirming who you are is not an ended session: the dialog that asked shows it.
  // A relayed 401 means the saved account (or this browser's hub session) ended: back to this server's own sign-in.
  const signedOut = res.status === 401 && !(STEP_UP.has(path) && await refusedProof(res));
  if (signedOut && hub.slot) { hub.slot = null; location.assign(adminHref('/accounts?error=reauth')); }
  else if (signedOut && !path.startsWith('/login') && !isPublicAdminPath()) location.assign(adminHref('/login'));
  return readReply<T>(res);
}

export const api = {
  /** `signal`: pass React Query's (`queryFn: ({ signal }) => …`) so a superseded or unmounted read is aborted. */
  get: <T>(p: string, opts?: { signal?: AbortSignal }) => req<T>('GET', p, undefined, opts?.signal),
  post: <T>(p: string, b?: unknown, headers?: Record<string, string>) => req<T>('POST', p, b ?? {}, undefined, headers),
  patch: <T>(p: string, b?: unknown) => req<T>('PATCH', p, b ?? {}),
  put: <T>(p: string, b?: unknown) => req<T>('PUT', p, b ?? {}),
  del: <T>(p: string) => req<T>('DELETE', p),
};

/** Fetch a file (e.g. CSV export) with auth headers and trigger a download. */
export async function downloadFile(path: string, filename: string): Promise<void> {
  const headers: Record<string, string> = {};
  if (auth.store) headers['x-store-slug'] = auth.store;
  const res = await fetch(`${adminBase()}${path}`, { headers, credentials: 'include' });
  if (!res.ok) await readReply(res, `export failed (${res.status})`);
  const blob = await res.blob();
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url; a.download = filename; document.body.appendChild(a); a.click(); a.remove();
  URL.revokeObjectURL(url);
}

/** Like downloadFile, but the filename and counts come from the response (#381 Order Export: "Downloaded: … — N orders, M rows"). */
// The xlsx export streams, so it sends no counts; the CSV route still does. A missing header is null, not 0.
export async function downloadExport(path: string): Promise<{ filename: string; orders: number | null; rows: number | null }> {
  // QA preview (VITE_QA_MOCK + ?qa=1 only): report a mocked download instead of fetching.
  const mock = await qaMock(path.split('?')[0]!, new URLSearchParams(path.split('?')[1] ?? ''), { method: 'GET' });
  if (mock) return mock.data as { filename: string; orders: number | null; rows: number | null };
  const headers: Record<string, string> = {};
  if (auth.store) headers['x-store-slug'] = auth.store;
  const res = await fetch(`${adminBase()}${path}`, { headers, credentials: 'include' });
  if (!res.ok) await readReply(res, `export failed (${res.status})`);
  const filename = /filename="([^"]+)"/.exec(res.headers.get('content-disposition') ?? '')?.[1] ?? 'orders_export.xlsx';
  const blob = await res.blob();
  const url = URL.createObjectURL(blob);
  const a = document.createElement('a');
  a.href = url; a.download = filename; document.body.appendChild(a); a.click(); a.remove();
  URL.revokeObjectURL(url);
  const count = (name: string) => { const v = res.headers.get(name); return v === null ? null : Number(v); };
  return { filename, orders: count('x-export-orders'), rows: count('x-export-rows') };
}

export interface AssetRow { id: string; path: string; url: string; width: number | null; height: number | null; alt: string | null }

/** Upload an image. With a private bucket (Settings > Picture storage) the file goes straight there and the server makes the web versions
 *  of it, with the store's watermark if asked; without one it goes through the server. */
export async function uploadAsset(file: File, alt?: string, watermark = false): Promise<AssetRow> {
  const start = await api.post<{ direct: boolean; id?: string; url?: string; contentType?: string }>('/assets/uploads', { name: file.name, size: file.size });
  if (!start.direct) return uploadThroughServer(file, alt);
  let sent: Response;
  try {
    sent = await fetch(start.url!, { method: 'PUT', headers: { 'content-type': start.contentType! }, body: file, credentials: 'omit' });
  } catch {
    throw new Error('the picture storage could not be reached. Check the connection, and the CORS rule of the bucket (Settings > Picture storage)');
  }
  if (!sent.ok) throw new Error(`the picture storage refused the file (${sent.status})`);
  return api.post<AssetRow>(`/assets/uploads/${start.id}/finish`, { alt: alt || undefined, watermark: watermark || undefined });
}

/** Download the untouched file of a picture from the store's bucket. */
export async function downloadOriginal(assetId: string): Promise<void> {
  const { url, name } = await api.post<{ url: string; name: string }>(`/assets/${assetId}/original-link`);
  const a = document.createElement('a');
  a.href = url; a.download = name; a.rel = 'noreferrer'; document.body.appendChild(a); a.click(); a.remove();
}

/** The browser sets the multipart boundary, so content-type must not be set here (unlike the JSON `req`). WP8c. */
async function uploadThroughServer(file: File, alt?: string): Promise<AssetRow> {
  const headers: Record<string, string> = {};
  if (auth.store) headers['x-store-slug'] = auth.store;
  addCsrf(headers);
  const fd = new FormData();
  fd.append('file', file);
  if (alt) fd.append('alt', alt);
  const res = await fetch(`${adminBase()}/assets`, { method: 'POST', headers, credentials: 'include', body: fd });
  return readReply<AssetRow>(res, `upload failed (${res.status})`);
}

// ── shared types ────────────────────────────────────────────────────────────
export interface StoreAccess { storeId: string; slug: string; name: string; currency: string; role: string;
  /** What a member of staff was granted; owners and managers may do everything. */
  permissions?: Record<string, unknown> | null;
  /** false for a site without products, cart or checkout; else absent. */
  selling?: false;
  /** true for a site of galleries, whether it sells or not; else absent. */
  portfolio?: true; }
export interface Me { email: string; kind: 'human' | 'agent'; auth: 'session' | 'api_token'; isInstallationAdmin: boolean; stores: StoreAccess[]; totpEnabled?: boolean; passkeyEnabled?: boolean; passkeyReviewRequired?: boolean; totpEnrollmentRequired?: boolean; }
export interface AgentRow { id: string; adminUserId: string; name: string; email: string; role: string; createdBy: string | null; createdAt: string; lastUsedAt: string | null; expiresAt: string | null; }
export type SecondFactorMethod = 'totp' | 'passkey' | 'recovery_code';
export interface LoginResp {
  token?: string; csrfToken?: string; totpEnrollmentRequired?: boolean; admin?: { email: string }; stores?: StoreAccess[];
  /** Issue #333 step 1 for an account with a second factor: no session yet; redeem `challengeToken` at /login/2fa. */
  twoFactorRequired?: boolean; challengeToken?: string; expiresInSeconds?: number; methods?: SecondFactorMethod[];
}
export interface Page<T> { items: T[]; total: number; page: number; pageSize: number; }

export interface OrderRow { code: string; state: string; status?: string; paymentStatus?: string; fulfillmentStatus?: string; shippingMethodName?: string | null; isPreOrder?: boolean; isDemo?: boolean; grandTotal: number; currency: string; placedAt: string | null; createdAt: string; email: string | null; customerName?: string | null; firstName?: string | null; lastName?: string | null;
  /** #406: units still to ship, of those on pre-order, and units shipped. Removed (refunded before shipping) units are in none. */
  openQty?: number; openPreOrderQty?: number; shippedQty?: number; removedQty?: number;
  /** #446: the order has a line that ships later. Not sent by the admin order routes yet. */
  hasBackorder?: boolean; }
export interface Dashboard {
  store: { slug: string; name: string; currency: string; published: boolean };
  revenue: number; orders: number; aov: number; pendingFulfillment: number; customers: number; lowStock: number;
  /** #473: warehouse sync issues; null when the store has no warehouse sync. */
  warehouseIssues?: number | null;
  recentOrders: OrderRow[];
}
export interface OrderDetail {
  /** #446: any line ships later. Not sent by the admin order route yet. */
  hasBackorder?: boolean;
  code: string; state: string; currency: string; shippingMethodCode?: string | null; shippingMethodName?: string | null;
  subtotal: number; discountTotal: number; shippingTotal: number; taxTotal: number; grandTotal: number;
  placedAt: string | null; createdAt: string;
  shippingAddress: Record<string, unknown> | null; billingAddress: Record<string, unknown> | null;
  customer: { id: string; email: string; firstName: string | null; lastName: string | null; phone: string | null } | null;
  /** #374: the order's own checkout contact (shown when no customer is linked). */
  contact?: { name: string | null; email: string | null; phone: string | null } | null;
  hasPostedCredit?: boolean;
  lines: { backorder?: boolean; shipLabel?: string | null; id: string; sku: string; name: string; quantity: number; orderedQty?: number; editRemovedQty?: number; refundQuantity?: number; refundAvailableQuantity?: number; refundCashAmounts?: number[] | null; refundUnitPrice?: number | null; unitPrice: number; lineTotal: number; fulfilledQty: number; cancelledQty: number; refundedQty: number }[];
  payments: { id: string; method: string; amount: number; state: string; providerRef: string | null; createdAt: string }[];
  fulfillments: {
    id: string; state: string; trackingCode: string | null; carrier: string | null;
    locationId: string | null; notifyCustomer: boolean; createdAt: string;
    lines: { orderLineId: string; quantity: number }[];
  }[];
  refunds: {
    id: string; state: string; amount: number; itemsAmount: number | null; shippingAmount: number | null;
    creditRestoration?: { state: 'posted' | 'not_applicable' | 'reconciliation_required'; amount: number; errorCode?: string } | null;
    reason: string | null; createdAt: string;
    lines: { orderLineId: string; quantity: number; amount: number; restock: boolean }[];
  }[];
  locations: { id: string; name: string; code: string; isDefault: boolean }[];
  events: { id: string; action: string; fromState: string | null; toState: string | null; actor: string | null; at: string; data?: { note?: string } & Record<string, unknown> }[];
}
type RefundLineBasis = Pick<OrderDetail['lines'][number], 'quantity' | 'refundQuantity' | 'refundAvailableQuantity' | 'refundCashAmounts' | 'refundUnitPrice' | 'refundedQty'>;

/** Current API availability already excludes returned/reserved units. */
export function refundAvailableUnits(line: RefundLineBasis): number | null {
  if (Object.hasOwn(line, 'refundAvailableQuantity')) {
    const available = line.refundAvailableQuantity;
    return typeof available === 'number' && Number.isSafeInteger(available) && available >= 0 ? available : null;
  }
  const quantity = line.refundQuantity ?? line.quantity;
  if (!Number.isSafeInteger(quantity) || quantity < 0 || !Number.isSafeInteger(line.refundedQty) || line.refundedQty < 0) return null;
  return Math.max(0, quantity - line.refundedQty);
}

/** Null means cash basis is unproven; zero is a valid proven cash amount. */
export function refundCashForQuantity(line: RefundLineBasis, quantity: number): number | null {
  const available = refundAvailableUnits(line);
  if (available === null || !Number.isSafeInteger(quantity) || quantity < 1 || quantity > available) return null;
  if (Object.hasOwn(line, 'refundCashAmounts')) {
    const amounts = line.refundCashAmounts;
    if (!Array.isArray(amounts) || amounts.length !== available) return null;
    let previous = 0;
    for (const amount of amounts) {
      if (!Number.isSafeInteger(amount) || amount < previous) return null;
      previous = amount;
    }
    return amounts[quantity - 1];
  }
  const price = line.refundUnitPrice;
  if (typeof price !== 'number' || !Number.isSafeInteger(price) || price < 0) return null;
  const amount = price * quantity;
  return Number.isSafeInteger(amount) ? amount : null;
}

/** Blank selection refunds all remaining units, so every current cash proof must be valid. */
export function refundCashForRemainingLines(lines: readonly RefundLineBasis[]): number | null {
  let total = 0;
  for (const line of lines) {
    const available = refundAvailableUnits(line);
    if (available === null) return null;
    if (available === 0) {
      // Current API proof failures also report zero availability; validate the vector even for hidden lines.
      if (Object.hasOwn(line, 'refundCashAmounts') && (!Array.isArray(line.refundCashAmounts) || line.refundCashAmounts.length !== 0)) return null;
      continue;
    }
    const amount = refundCashForQuantity(line, available);
    if (amount === null || !Number.isSafeInteger(total + amount)) return null;
    total += amount;
  }
  return total;
}
export interface ProductRow { id: string; slug: string; name: string; status: string; assetPath: string | null; variants: number; minPrice: number | null; stock: number; }
export interface VariantRow { id: string; sku: string; name: string; price: number; salePrice: number | null; isPreOrder?: boolean; preOrderPrice?: number | null; shipDate?: string | null; shipDateLabel?: string | null; enabled: boolean; updatedAt?: string; onHand: number; allocated: number;
  /** #446: `available` is total sellable (on hand + incoming - held); `shipsNow` is what leaves the warehouse now. Absent on older API builds. */
  available: number; incoming?: number; backorderLabel?: string | null; shipsNow?: number; optionIds?: string[]; }
export interface ProductImage { assetId: string; path: string; url: string; position: number; }
export interface ProductDetail { id: string; slug: string; name: string; description: string | null; status: string; assetPath: string | null; featuredAssetId: string | null; images: ProductImage[]; variants: VariantRow[];
  /** #406: sent back as expectedUpdatedAt on save; a newer row is a 409 conflict. */
  updatedAt?: string; }
export interface CustomerRow { id: string; email: string; firstName: string | null; lastName: string | null; createdAt: string; orders: number; spent: number; }
export interface CustomerDetail {
  id: string; email: string; firstName: string | null; lastName: string | null; phone: string | null; emailVerified: boolean; createdAt: string;
  /** Absent on older API builds; the edit form never sends tags it did not load. */
  tags?: string[] | null;
  orderCount: number; spent: number;
  addresses: { fullName: string | null; line1: string; line2: string | null; city: string; province: string | null; postalCode: string | null; country: string; phone: string | null }[];
  orders: OrderRow[];
}

export interface CollectionRow { id: string; slug: string; name: string; parentId: string | null; products: number;
  /** Its place among those with the same parent. Absent: after the placed ones, by name. */
  position?: number; }
export interface CollectionDetail { id: string; slug: string; name: string; description: string | null; parentId: string | null; published: boolean; products: { id: string; name: string; status: string; position: number }[];
  /** The key in the gallery's private link; absent without one, and for who may only read. */
  shareKey?: string; }
/** #578: a picture of a collection's gallery. `coverAssetId` of the list is null until one is chosen. */
export interface GalleryPicture { assetId: string; path: string; url: string; position: number; width: number | null; height: number | null; alt: string | null;
  /** The untouched file is in the store's bucket, and you may download it. */
  original?: boolean;
  /** The product that has this picture. */
  productId?: string | null; }
export interface GalleryPage { items: GalleryPicture[]; total: number; coverAssetId: string | null; }
export interface InventoryRow { variantId: string; sku: string; name: string; productName: string; onHand: number; allocated: number; available: number;
  /** #446: units not in the warehouse yet, their ship label, and what ships now. */
  incoming?: number; backorderLabel?: string | null; shipsNow?: number; }
export interface StockMovementRow { id: string; delta: number; reason: string; actor: string | null; refOrderId: string | null; createdAt: string; }
export interface StockLocationRow { locationId: string; name: string; code: string; onHand: number; }

// ── one-click install (WS-B) ──────────────────────────────────────────────────
/** One line of the launch readiness, as the server decided it. `requirement` and the fields after it are absent on older servers. */
export interface ChecklistItem {
  ok: boolean; detail: string;
  requirement?: 'required' | 'recommended' | 'manual' | 'not_applicable';
  /** verified: proven to work. configured: set, not proven. unavailable: the server cannot tell this account. */
  state?: 'verified' | 'configured' | 'missing' | 'unavailable';
  blocksPublish?: boolean;
  checkedAt?: string | null;
}
export type ChecklistKey = 'products' | 'domain' | 'payments' | 'email' | 'shipping' | 'tax' | 'shippingAndTax' | 'recoveryKit' | 'offSiteBackup';
export type Checklist = Partial<Record<ChecklistKey, ChecklistItem>>;
/** Where this store's shop is served, as the server knows it. Absent on older servers. */
export interface StorefrontState { kind: 'none' | 'external' | 'bundled'; url: string | null; reason: 'not_configured' | 'admin_address' | 'other_store' | null; }
export interface RecoveryKit { kitId: string | null; generatedAt: string; masterKeyPresent: boolean; masterKey: string | null; note: string; }

export function assetUrl(path: string | null): string | null {
  if (!path) return null;
  return path.startsWith('http') ? path : `/assets/${path.replace(/^\/+/, '')}`;
}

/** The small version of a stored picture, for a grid; the picture itself where there is none. */
export const thumbUrl = (path: string): string => (path.startsWith('http') ? path : `${assetUrl(path)}?preset=small`);

/** GET a non-JSON body (e.g. the invoice's ?format=html) with the session cookie + active-store header. */
export async function apiText(path: string): Promise<string> {
  const headers: Record<string, string> = {};
  if (auth.store) headers['x-store-slug'] = auth.store;
  const res = await fetch(`${adminBase()}${path}`, { headers, credentials: 'include' });
  if (!res.ok) await readReply(res);
  return res.text();
}

// ── #355: saved accounts (this server as a hub) ──────────────────────────────
export interface HubTarget { id: string; label: string }
export interface HubAccount { id: string; targetId: string; targetLabel: string; adminEmail: string; expiresAt: string; lastUsedAt: string | null }

async function hubReq<T>(method: string, path: string, body?: unknown): Promise<T> {
  const headers: Record<string, string> = { 'content-type': 'application/json' };
  if (method !== 'GET') { const t = hub.csrf; if (t) headers['x-hub-csrf'] = t; }
  const res = await fetch(`/v1/hub${path}`, { method, headers, credentials: 'include', body: body === undefined ? undefined : JSON.stringify(body) }).catch((e: unknown) => { throw networkError(e); });
  return readReply<T>(res);
}

export const hubApi = {
  /** Starts or resumes this browser's hub session (keeping its CSRF token for this tab), then lists saved accounts. */
  async load(): Promise<{ targets: HubTarget[]; accounts: HubAccount[] }> {
    hub.csrf = (await hubReq<{ csrf: string }>('POST', '/session')).csrf;
    return hubReq('GET', '/accounts');
  },
  /** The target's sign-in page for a new saved account. */
  async enrol(targetId: string): Promise<string> { return (await hubReq<{ redirectTo: string }>('POST', '/enrol', { targetId })).redirectTo; },
  remove: (id: string) => hubReq<{ ok: true }>('DELETE', `/accounts/${id}`),
};
