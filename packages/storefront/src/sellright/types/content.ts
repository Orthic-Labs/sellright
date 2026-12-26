/**
 * Native content/SEO/misc types for the storefront.
 *
 * `components['schemas']` in the generated OpenAPI schema
 * (`@sellright/storefront-client`) is `never` — none of the content-area
 * endpoints (blog, track, contact, newsletter, affiliate, SEO) publish a
 * named OpenAPI component schema, only inline per-path shapes. So these
 * types are hand-authored against the deployed API contract (engine/internal:
 * `content`, `account/orders.go`, `checkout/request.go`) rather than generated — but they are the SAME native
 * vocabulary the API actually returns. Kept in one file so every consumer in
 * this area (routes, services, components) imports from here instead of
 * reaching for `~/types.ts`.
 */

// ── Guest order tracking (GET /v1/shop/track) ────────────────────────────────

/** The API's real order.state (`engine/internal/orderstate`). Shipment
 *  progress is a SEPARATE concept that lives on fulfillments, not on this
 *  enum — there is no 'PaymentSettled'/'Shipped'/'Delivered' order state. */
export type TrackedOrderState = 'PendingPayment' | 'Paid' | 'PartiallyRefunded' | 'Refunded' | 'Cancelled';

/** `engine/internal/migrations/sql` `fulfillmentState` enum. */
export type TrackedFulfillmentState = 'Pending' | 'Shipped' | 'Delivered' | 'Cancelled';

/** UI-only derived status — never persisted, never sent by the API. Folds
 *  order.state + fulfillment state into one label the tracking page can
 *  switch on, without inventing fake order states. */
export type TrackedOrderDisplayStatus =
	| 'AwaitingPayment'
	| 'Processing'
	| 'PartiallyShipped'
	| 'Shipped'
	| 'Delivered'
	| 'Refunded'
	| 'Cancelled';

/** Canonical address shape (matches the `address` table and
 *  `normalizeAddress()` in `engine/internal/checkout/request.go`: line1/line2/
 *  country/phone — not the storefront's old legacy streetLine1/
 *  countryCode/phoneNumber aliases that function accepts as INPUT only). */
export interface TrackedAddress {
	fullName: string | null;
	line1: string | null;
	line2: string | null;
	city: string | null;
	province: string | null;
	postalCode: string | null;
	country: string | null;
	phone: string | null;
}

export interface TrackedFulfillment {
	state: TrackedFulfillmentState;
	trackingCode: string | null;
	carrier: string | null;
	updatedAt: string | null;
}

export interface TrackedOrderLine {
	sku: string;
	name: string;
	/** The product the variant belongs to; null on orders from before it was kept. */
	productName?: string | null;
	quantity: number;
	unitPrice: number;
	lineTotal: number;
	isPreOrder: boolean;
	shipDate: string | null; shipDateLabel?: string | null;
	/** #393: the product image (asset path or URL) the tracking page shows beside the line, or null. */
	image?: string | null;
	/** #446: a snapshot of the line at purchase (absent on an older API = false / null). */
	backorder?: boolean;
	shipLabel?: string | null;
}

/** `engine/internal/account/orders.go` `OrderPaymentFact` — the guest
 *  tracking endpoint returns real payment facts (`loadOrderPayments`), the
 *  storefront just never typed or rendered them before this change. */
export interface TrackedPayment {
	method: string;
	state: string;
	amount: number;
	providerRef: string | null;
	errorMessage: string | null;
	createdAt: string;
	/** Brand and last four digits, both or neither. */
	cardBrand?: string | null;
	cardLast4?: string | null;
}

export interface TrackedOrder {
	code: string;
	state: TrackedOrderState;
	displayStatus: TrackedOrderDisplayStatus;
	placedAt: string | null;
	currency: string;
	subtotal: number;
	shippingTotal: number;
	taxTotal: number;
	discountTotal: number;
	grandTotal: number;
	shippingAddress: TrackedAddress | null;
	fulfillments: TrackedFulfillment[];
	payments: TrackedPayment[];
	lines: TrackedOrderLine[];
	/** #446: any line is a backorder line (absent on an older API = false). */
	hasBackorder?: boolean;
}

export type TrackOrderResult =
	| { success: true; order: TrackedOrder }
	| { success: false; error: string };

// ── Newsletter + subscriber lifecycle ────────────────────────────────────────

export interface SubscriberActionResult {
	ok: boolean;
	message?: string;
}

// ── Affiliate self-serve dashboard (GET /v1/shop/affiliate) ─────────────────

export interface AffiliateStatsResult {
	success: boolean;
	error?: string | null;
	email?: string | null;
	couponCode?: string | null;
	rate?: number | null;
	totals?: {
		earnedUsd: number;
		paidUsd: number;
		owedUsd: number;
		orderCount: number;
		rangeStart: string | null;
		rangeEnd: string | null;
	} | null;
	orders?: Array<{
		redactedCode: string;
		placedAt: string;
		itemCount: number;
		subtotalUsd: number;
		commissionUsd: number;
		state: string;
	}> | null;
	topProducts?: Array<{
		name: string;
		sku: string;
		qtySold: number;
		revenueUsd: number;
	}> | null;
	settles?: Array<{
		amountUsd: number;
		periodStartAt: string | null;
		periodEndAt: string;
		settledAt: string;
		txRef?: string | null;
	}> | null;
}

// ── SEO: JSON-LD (typed loosely — schema.org shapes are arbitrary key bags) ──

export type JsonLdItem = Record<string, unknown>;

export type SitemapKind = 'index' | 'main' | 'products' | 'blog' | 'collections';
