/**
 * L11: the checkout order summary at first paint. The checkout route's loader makes ONE extra live read of the cart the
 * request's `sr_cart` cookie names (pricingIntent=checkout), on the server, per document request: no cache, nothing kept
 * between requests. The result is DISPLAY ONLY: the summary shows it until the client's LOCKED checkout-entry read lands
 * and replaces it. It never reaches the cart mirror, never sets `pricingIntent` on the client cart, and never gates
 * PLACE ORDER (that still needs the client read's `localCart.cart.pricingIntent === 'checkout'`).
 *
 * Any failure, timeout or doubt is `null`: the page then behaves exactly as without this read (skeleton, client path).
 */
import { resolveAssetPath } from '~/sellright/types/catalog';
import type { Cart, ServerCart } from '~/sellright/types/cart';

/** Upper bound on the server read: past it the document renders without it (the skeleton, as before). */
export const SERVER_CART_TIMEOUT_MS = 1500;

/** The client's own default destination (CountryPreferenceService DEFAULT_COUNTRY) when nothing says otherwise. */
const DEFAULT_SHIP_COUNTRY = 'US';

/** #425: the `countryCode` cookie the server (and the edge reads Worker, edge/edge-reads.worker.js) sets from the visitor's country
 *  when there is none: read by the browser (the early script, the checkout boot, the layout), so not HttpOnly. */
export const COUNTRY_COOKIE_OPTIONS = { path: '/', maxAge: 60 * 60 * 24 * 30, sameSite: 'lax' as const, secure: true };

/** The ship country the server read quotes for: the country cookie when it is a valid code, else the visitor's country from the edge
 *  (`cf-ipcountry`, the same source the client's geo default comes from), else the client's default. #425: the server quote and the
 *  client's entry read then price the same destination, so the first total painted is the one that stays. */
export function serverCartShipCountry(cookieValue: string | null | undefined, ipCountry?: string | null): string {
  for (const candidate of [cookieValue, ipCountry]) {
    const code = (candidate ?? '').trim().toUpperCase();
    if (/^[A-Z]{2}$/.test(code) && code !== 'XX' && code !== 'T1') return code;
  }
  return DEFAULT_SHIP_COUNTRY;
}

/**
 * The display copy of a server cart, or null when it must not be shown: a response for another cart, a cart that is not
 * an active one (a converted cart resumes its order instead), a quote that is not the checkout quote, or no lines.
 * Identity fields (token, email, customer) are dropped: the summary does not use them and the page must not carry them.
 */
export function toDisplayCart(server: ServerCart | null | undefined, requestToken: string): Cart | null {
  if (!server || server.token !== requestToken) return null;
  if (server.status !== 'active' || server.pricingIntent !== 'checkout') return null;
  if (!Array.isArray(server.lines) || server.lines.length === 0) return null;
  return {
    ...server,
    token: '',
    email: null,
    customerId: null,
    // Same asset-root resolution as CartService.toCartLine (no client enrichment exists on a fresh document either).
    lines: server.lines.map((line) => ({ ...line, image: resolveAssetPath(line.image ?? null) })),
  };
}

type CartGet = (
  path: '/v1/shop/cart/{token}',
  init: {
    params: { path: { token: string }; query: { pricingIntent: 'checkout'; shipCountry: string; includeShippingMethods: '1' } };
    signal: AbortSignal;
  },
) => Promise<{ data?: ServerCart }>;

/**
 * One live server-side GET of the checkout quote. Never throws, never logs the token: null on a missing token, an error,
 * an empty body or the timeout (the request is aborted, and the result is null even if the transport ignores the abort).
 */
export async function readCheckoutServerCart(
  get: CartGet,
  token: string | null | undefined,
  shipCountry: string,
  timeoutMs: number = SERVER_CART_TIMEOUT_MS,
): Promise<Cart | null> {
  if (!token) return null;
  const abort = new AbortController();
  let timer: ReturnType<typeof setTimeout> | undefined;
  const timeout = new Promise<null>((resolve) => {
    timer = setTimeout(() => { abort.abort(); resolve(null); }, timeoutMs);
  });
  const read = (async () => {
    try {
      const { data } = await get('/v1/shop/cart/{token}', {
        // #425: quote shipping in the same read (the API prices the cart with the requested method, else the cheapest eligible: the
        // client entry read's own rule), so the summary's total includes shipping instead of changing when the client read lands.
        params: { path: { token }, query: { pricingIntent: 'checkout', shipCountry, includeShippingMethods: '1' } },
        signal: abort.signal,
      });
      return toDisplayCart(data, token);
    } catch {
      return null;
    }
  })();
  try {
    return await Promise.race([read, timeout]);
  } finally {
    clearTimeout(timer);
  }
}

/**
 * The cart the checkout order summary shows for one request's cookies: the `sr_cart` token and the `countryCode` value, read as
 * today's server-rendered summary reads them. ONE function for the document loader (routes/checkout/index.tsx useCheckoutServerCart)
 * and for the shell's /api/live/checkout-summary/ endpoint, so both produce the same numbers. No token: null, no API call.
 */
export function readCheckoutSummaryCart(
  get: CartGet,
  tokenCookie: string | null | undefined,
  countryCookie: string | null | undefined,
  ipCountry?: string | null,
  timeoutMs: number = SERVER_CART_TIMEOUT_MS,
): Promise<Cart | null> {
  return readCheckoutServerCart(get, tokenCookie, serverCartShipCountry(countryCookie, ipCountry), timeoutMs);
}

/** The /api/live/checkout-summary/ answer: the display cart, or null (no cookie, no lines, not an active checkout quote, any failure). */
export interface CheckoutSummaryResponse {
  cart: Cart | null;
  /** #425: the destination the server quoted (serverCartShipCountry). The page adopts it as the geolocated country when the
   *  shopper has no stored one, so its own checkout read prices the same destination (never a different total a moment later). */
  shipCountry?: string;
}

export type SummarySource = 'client' | 'server' | 'skeleton';

/**
 * What the order summary renders. After loading: the client cart (unchanged). While loading: the client cart once the
 * checkout-entry live read has landed with an active cart; before that, the server read; else the skeleton.
 *
 * #412 `shell` (the ADR-0001 cacheable shell, no server read): the cart mirror of a shell document starts empty and is filled
 * only by this document's live entry read (started at document start), so an active cart with lines in it IS that read. The
 * summary shows it as soon as it lands, not after the checkout page's own code has also taken the read over.
 */
export function checkoutSummarySource(input: {
  pageLoading: boolean;
  entryReadDone: boolean;
  client: { status: string; lineCount: number };
  hasServerCart: boolean;
  shell?: boolean;
}): SummarySource {
  if (!input.pageLoading) return 'client';
  const clientReady = input.client.status === 'active' && input.client.lineCount > 0;
  if (input.entryReadDone || input.shell) return clientReady ? 'client' : 'skeleton';
  return input.hasServerCart ? 'server' : 'skeleton';
}

/** A MIXED cart (pre-order and regular lines), as useHasMixedPreOrder computes it for the client cart. */
export function hasMixedPreOrder(lines: ReadonlyArray<{ isPreOrder?: boolean | null }>): boolean {
  return lines.some((l) => !!l.isPreOrder) && lines.some((l) => !l.isPreOrder);
}

/**
 * ADR-0001 #412: what the checkout loader returns for a cacheable shell (SHELL_CACHE=1): no cart and no price, only "this document
 * is the shell". The page then paints the form at once (it holds no per-visitor value) beside the reserved summary skeleton, and
 * starts the LOCKED checkout-entry live reads at document ready (qinit). With the switch off the loader never returns it.
 */
export interface CheckoutShellMarker {
  shell: true;
}

export const CHECKOUT_SHELL: CheckoutShellMarker = { shell: true };

/** The checkout loader's value: the L11 display cart, the shell marker, or nothing. */
export type ServerCartValue = Cart | CheckoutShellMarker | null;

export function isCheckoutShell(value: unknown): value is CheckoutShellMarker {
  return !!value && typeof value === 'object' && (value as { shell?: unknown }).shell === true;
}

/** The display cart of a loader value (null for the shell marker). */
export function displayServerCart(value: ServerCartValue | undefined): Cart | null {
  return value && !isCheckoutShell(value) ? value : null;
}

/**
 * The empty-cart view instead of the form: after the LOCKED entry read, whenever the cart is empty; before it, only when the
 * document request carried no cart cookie (no cart the server could know of), so that view paints from SSR (LCP). The entry
 * read still runs and replaces it with the form when it finds lines.
 */
export function showsEmptyCart(input: { isCartEmpty: boolean; pageLoading: boolean; noCartCookie?: boolean }): boolean {
  return input.isCartEmpty && (!input.pageLoading || !!input.noCartCookie);
}

/** What the page's first paint keeps places free for. `stripe`: the store's card gateway is Stripe; null: not known. `points`: its points program is on. */
export interface StoreFacts { stripe: boolean | null; points: boolean }
type PublicConfig = { stripeConfigured?: boolean; stripePublishableKey?: string | null; loyalty?: { enabled?: boolean } | null };

/** These settings of the store; not known when the answer fails or is not there in time. */
export async function storeFacts(read: () => Promise<{ data?: PublicConfig | null }>, timeoutMs = 500): Promise<StoreFacts> {
  const unknown: StoreFacts = { stripe: null, points: false };
  let timer: ReturnType<typeof setTimeout> | undefined;
  const late = new Promise<StoreFacts>((resolve) => { timer = setTimeout(() => resolve(unknown), timeoutMs); });
  try {
    return await Promise.race([read().then(({ data }) => (data ? { stripe: !!data.stripeConfigured && !!data.stripePublishableKey, points: !!data.loyalty?.enabled } : unknown)), late]);
  } catch {
    return unknown;
  } finally {
    clearTimeout(timer);
  }
}
