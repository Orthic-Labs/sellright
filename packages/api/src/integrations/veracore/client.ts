/**
 * VeraCore client: the warehouse system Avid Logistics runs for a store's fulfilment.
 *
 * Contract, read 2026-11-30 from the warehouse's own published definitions:
 *   - REST  `{base}/VeraCore/Public.Api/swagger/v1/docs`: POST /api/Login ({userName, password, systemId} -> {token,
 *     utcExpirationDate}), GET /api/GetInventory (available stock; the web service user needs the 'Inventory' permission).
 *   - SOAP  `{base}/pmomsws/oms.asmx?wsdl` (namespace http://omscom/): AddOrder posts a LIVE order; GetOrderInfo reads one,
 *     including its shipped packages and tracking numbers. Both authenticate with the web service user in an
 *     AuthenticationHeader. Element order follows VeraCore's documented AddOrder sample (Header, Shipping, Money,
 *     Payment, OrderedBy, ShipTo, BillTo, Offers).
 *
 * Per deployment: off unless VERACORE_BASE_URL, VERACORE_USERNAME, VERACORE_PASSWORD and VERACORE_STORE_SLUG are set.
 * The password is a secret: env only, never logged (see detailOf).
 */
import { env } from '../../env.js';

export interface VeracoreConfig {
  baseUrl: string;
  username: string;
  password: string;
  systemId: string | null;
  storeSlug: string;
  /** Orders placed before this are never sent (they reached the warehouse the old way). Null = order push off. */
  ordersSince: Date | null;
  ordersApply: boolean;
  trackingApply: boolean;
  /** #473: write the warehouse's on-hand counts to stock (else compare and report only). */
  stockApply: boolean;
  sendPrices: boolean;
  /** SellRight shipping method code -> VeraCore freight code. */
  freightCodes: Record<string, string>;
}

export type VeracoreFetch = (url: string, init: RequestInit) => Promise<Response>;

export function parseFreightCodes(raw: string | undefined): Record<string, string> {
  if (!raw?.trim()) return {};
  try {
    const v = JSON.parse(raw) as unknown;
    if (!v || typeof v !== 'object' || Array.isArray(v)) return {};
    return Object.fromEntries(Object.entries(v as Record<string, unknown>).filter((e): e is [string, string] => typeof e[1] === 'string' && !!e[1].trim()));
  } catch {
    return {};
  }
}

export function veracoreConfig(): VeracoreConfig | null {
  const baseUrl = env.VERACORE_BASE_URL?.trim().replace(/\/+$/, '');
  const username = env.VERACORE_USERNAME?.trim();
  const password = env.VERACORE_PASSWORD;
  const storeSlug = env.VERACORE_STORE_SLUG?.trim();
  if (!baseUrl || !username || !password || !storeSlug) return null;
  if (!/^https:\/\//i.test(baseUrl)) return null;
  const since = env.VERACORE_ORDERS_SINCE ? new Date(env.VERACORE_ORDERS_SINCE) : null;
  return {
    baseUrl, username, password, storeSlug,
    systemId: env.VERACORE_SYSTEM_ID?.trim() || null,
    ordersSince: since && !Number.isNaN(since.getTime()) ? since : null,
    ordersApply: env.VERACORE_ORDERS_APPLY === '1',
    trackingApply: env.VERACORE_TRACKING_APPLY === '1',
    stockApply: env.VERACORE_STOCK_APPLY === '1',
    sendPrices: env.VERACORE_SEND_PRICES === '1',
    freightCodes: parseFreightCodes(env.VERACORE_FREIGHT_CODES),
  };
}

/** Error text for logs and order state: bounded, with the password and anything address-like masked. */
export function detailOf(text: string, cfg?: Pick<VeracoreConfig, 'password'>): string {
  let t = text.replace(/\s+/g, ' ');
  if (cfg?.password) t = t.split(cfg.password).join('***');
  return t.replace(/<Password>[^<]*<\/Password>/gi, '<Password>***</Password>').replace(/bearer\s+\S+/gi, 'bearer ***').replace(/[^\s"@<>]+@[^\s"@<>]+/g, '***@***').slice(0, 300);
}

// ── XML ──────────────────────────────────────────────────────────────────────────────────────────────────────────────
const XML_ESC: Record<string, string> = { '<': '&lt;', '>': '&gt;', '&': '&amp;', '"': '&quot;', "'": '&apos;' };
/** Escape for XML text; characters XML 1.0 cannot carry are dropped. */
// eslint-disable-next-line no-control-regex
export const xmlEscape = (v: unknown) => String(v).replace(/[\u0000-\u0008\u000B\u000C\u000E-\u001F￾￿]/g, '').replace(/[<>&"']/g, (ch) => XML_ESC[ch]!);
const el = (name: string, value: unknown) => (value === null || value === undefined || String(value).trim() === '' ? '' : `<${name}>${xmlEscape(String(value).trim())}</${name}>`);
export const xmlUnescape = (v: string) => v.replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"').replace(/&apos;/g, "'").replace(/&amp;/g, '&');
const firstTag = (xml: string, tag: string): string | null => {
  const m = new RegExp(`<(?:\\w+:)?${tag}(?:\\s[^>]*)?>([\\s\\S]*?)</(?:\\w+:)?${tag}>`).exec(xml);
  return m ? xmlUnescape(m[1]!.trim()) : null;
};

const SOAP_NS = 'http://omscom/';
function envelope(cfg: Pick<VeracoreConfig, 'username' | 'password'>, body: string): string {
  return '<?xml version="1.0" encoding="utf-8"?>'
    + '<soap:Envelope xmlns:soap="http://schemas.xmlsoap.org/soap/envelope/" xmlns:xsi="http://www.w3.org/2001/XMLSchema-instance" xmlns:xsd="http://www.w3.org/2001/XMLSchema">'
    + `<soap:Header><AuthenticationHeader xmlns="${SOAP_NS}">${el('Username', cfg.username)}<Password>${xmlEscape(cfg.password)}</Password></AuthenticationHeader></soap:Header>`
    + `<soap:Body>${body}</soap:Body></soap:Envelope>`;
}

// ── order -> AddOrder ────────────────────────────────────────────────────────────────────────────────────────────────
export interface VeracoreOrderFacts {
  code: string;
  email: string | null;
  /** Canonical SellRight address: { fullName, line1, line2, city, province, postalCode, country, phone, company? }. */
  shippingAddress: Record<string, unknown> | null;
  shippingMethodCode: string | null;
  shippingMethodName: string | null;
  /** Minor units (cents). */
  shippingTotal: number;
  /** Only what is still to ship; unitPrice in minor units. */
  lines: Array<{ sku: string | null; quantity: number; unitPrice: number }>;
}

const text = (v: unknown) => (typeof v === 'string' ? v.trim() : '');
const dollars = (minor: number) => (Math.round(minor) / 100).toFixed(2);

/** "Ada Lovelace King" -> first "Ada", last "Lovelace King"; a single word is the last name (VeraCore needs one). */
export function splitName(full: string): { first: string; last: string } {
  const parts = full.split(/\s+/).filter(Boolean);
  if (parts.length <= 1) return { first: '', last: parts[0] ?? '' };
  return { first: parts[0]!, last: parts.slice(1).join(' ') };
}

export type BuiltOrder = { ok: true; xml: string; lineCount: number } | { ok: false; reason: string };

/** The AddOrder request for one order, or the reason it cannot be sent (nothing is sent half-formed). */
export function buildAddOrder(cfg: Pick<VeracoreConfig, 'username' | 'password' | 'sendPrices' | 'freightCodes'>, o: VeracoreOrderFacts): BuiltOrder {
  const a = o.shippingAddress ?? {};
  const name = text(a.fullName);
  if (!o.code.trim()) return { ok: false, reason: 'order has no code' };
  if (!name) return { ok: false, reason: 'shipping address has no name' };
  if (!text(a.line1) || !text(a.city) || !text(a.country)) return { ok: false, reason: 'shipping address is incomplete (street, city and country are required)' };
  const lines = o.lines.filter((l) => l.quantity > 0);
  if (!lines.length) return { ok: false, reason: 'nothing left to ship' };
  const noSku = lines.find((l) => !l.sku?.trim());
  if (noSku) return { ok: false, reason: 'a line has no SKU' };

  const { first, last } = splitName(name);
  const freightCode = o.shippingMethodCode ? cfg.freightCodes[o.shippingMethodCode] : undefined;
  const shipping = freightCode
    ? `<Shipping>${el('FreightCode', freightCode)}</Shipping>`
    : o.shippingMethodName?.trim() ? `<Shipping>${el('ShipComments', `Ship method: ${o.shippingMethodName.trim()}`)}</Shipping>` : '';
  const money = cfg.sendPrices ? `<Money>${el('ShippingHandlingCharge', dollars(o.shippingTotal))}</Money>` : '<Money></Money>';
  const orderedBy = '<OrderedBy>'
    + el('FirstName', first) + el('LastName', last) + el('CompanyName', a.company)
    + el('Address1', a.line1) + el('Address2', a.line2) + el('City', a.city) + el('State', a.province)
    + el('PostalCode', a.postalCode) + el('Country', a.country) + el('Phone', a.phone) + el('Email', o.email)
    + '</OrderedBy>';
  const offers = lines.map((l) => '<OfferOrdered>'
    + `<Offer><Header>${el('ID', l.sku)}</Header></Offer>`
    + el('Quantity', Math.trunc(l.quantity))
    + (cfg.sendPrices ? el('UnitPrice', dollars(l.unitPrice)) : '')
    + '<OrderShipTo><Key>1</Key></OrderShipTo>'
    + '</OfferOrdered>').join('');
  const body = `<AddOrder xmlns="${SOAP_NS}"><order>`
    + `<Header>${el('ID', o.code)}${el('ReferenceNumber', o.code)}</Header>`
    + shipping + money + '<Payment></Payment>' + orderedBy
    + '<ShipTo><OrderShipTo><Flag>OrderedBy</Flag><Key>1</Key></OrderShipTo></ShipTo>'
    + '<BillTo><Flag>OrderedBy</Flag></BillTo>'
    + `<Offers>${offers}</Offers>`
    + '</order></AddOrder>';
  return { ok: true, xml: envelope(cfg, body), lineCount: lines.length };
}

// ── SOAP calls ───────────────────────────────────────────────────────────────────────────────────────────────────────
/** accepted: VeraCore created the order. rejected: VeraCore answered and refused (a SOAP fault). unknown: no clear answer
 *  (network error, timeout, a 5xx without a fault), so the order may or may not exist there. */
export type AddOrderOutcome =
  | { kind: 'accepted'; orderId: string | null }
  | { kind: 'rejected'; status: number; detail: string }
  | { kind: 'unknown'; status: number | null; detail: string };

async function soap(cfg: VeracoreConfig, action: 'AddOrder' | 'GetOrderInfo' | 'GetProductAvailabilities', xml: string, fetchImpl: VeracoreFetch): Promise<{ status: number; text: string } | { status: null; text: string }> {
  try {
    const res = await fetchImpl(`${cfg.baseUrl}/pmomsws/oms.asmx`, {
      method: 'POST',
      headers: { 'content-type': 'text/xml; charset=utf-8', SOAPAction: `"${SOAP_NS}${action}"` },
      body: xml,
      signal: AbortSignal.timeout(30_000),
      redirect: 'error',
    });
    return { status: res.status, text: await res.text().catch(() => '') };
  } catch (e) {
    return { status: null, text: e instanceof Error ? `${e.name}: ${e.message}` : 'network error' };
  }
}

export async function addOrder(cfg: VeracoreConfig, xml: string, fetchImpl: VeracoreFetch = fetch): Promise<AddOrderOutcome> {
  const r = await soap(cfg, 'AddOrder', xml, fetchImpl);
  if (r.status === null) return { kind: 'unknown', status: null, detail: detailOf(r.text, cfg) };
  const fault = firstTag(r.text, 'faultstring');
  if (fault !== null) return { kind: 'rejected', status: r.status, detail: detailOf(fault, cfg) };
  if (r.status >= 200 && r.status < 300 && /AddOrderResponse/.test(r.text)) return { kind: 'accepted', orderId: firstTag(r.text, 'OrderID') };
  if (r.status >= 400 && r.status < 500 && r.status !== 408 && r.status !== 429) return { kind: 'rejected', status: r.status, detail: detailOf(r.text, cfg) };
  return { kind: 'unknown', status: r.status, detail: detailOf(r.text, cfg) };
}

/** VeraCore's wording for an order it does not hold, observed 2026-11-30: "Invalid Order ID <id>". */
const ORDER_MISSING = /invalid\s+order\s+id|order[^.]{0,40}not\s+found|does\s+not\s+exist/i;

/** Whether VeraCore already holds this order: 'missing' only when VeraCore says so in words; anything unclear is 'error'. */
export async function orderExists(cfg: VeracoreConfig, code: string, fetchImpl: VeracoreFetch = fetch): Promise<'exists' | 'missing' | 'error'> {
  const r = await soap(cfg, 'GetOrderInfo', envelope(cfg, `<GetOrderInfo xmlns="${SOAP_NS}">${el('orderId', code)}</GetOrderInfo>`), fetchImpl);
  if (r.status === null) return 'error';
  const fault = firstTag(r.text, 'faultstring');
  if (fault !== null) return ORDER_MISSING.test(fault) ? 'missing' : 'error';
  return r.status >= 200 && r.status < 300 && /<(?:\w+:)?OrdHead[\s>]/.test(r.text) ? 'exists' : 'error';
}

/** What to do with an order that is due, given the warehouse's answer to "do you already hold it?" (#455). */
export function sendDecision(exists: 'exists' | 'missing' | 'error'): 'send' | 'already_held' | 'retry_later' {
  return exists === 'missing' ? 'send' : exists === 'exists' ? 'already_held' : 'retry_later';
}

/** The VeraCore order to read for a store order: its mapped id when a person set one (#458), else the order code. */
export function warehouseOrderIdFor(code: string, mapped: string | null | undefined): string {
  const m = (mapped ?? '').trim();
  return m || code;
}

// ── stock (SOAP GetProductAvailabilities) ──────────────────────────────────────────────────────────────────────────────
// #473: Avid does not grant the REST Public API (/api/GetInventory answers 403 "Missing permission 'Inventory'"); it
// enabled the SOAP web services instead (Elizabeth, 2026-12-03). One part number per call.

/** VeraCore's wording for a part number it does not know, observed 2026-12-18: "Invalid Search Criteria". */
const PART_MISSING = /invalid search criteria/i;

/** A count as the warehouse writes it, or null when it does not state one. A missing or blank count is unreadable, never
 *  zero (#516): zero would take the product off sale. */
function readCount(xml: string, tag: string): number | null {
  const raw = firstTag(xml, tag)?.trim();
  const n = raw ? Number(raw) : NaN;
  return Number.isInteger(n) && Math.abs(n) <= 2_147_483_647 ? n : null;
}

export type PartStock = { kind: 'found'; partNumber: string; onHand: number; available: number } | { kind: 'missing' } | { kind: 'error'; detail: string };

/** On-hand and available units for one part number, summed over the warehouse's locations. The part number is sent
 *  as given, untrimmed, so a warehouse ID with stray spaces can be probed. */
export async function getPartStock(cfg: VeracoreConfig, partNumber: string, fetchImpl: VeracoreFetch = fetch): Promise<PartStock> {
  const r = await soap(cfg, 'GetProductAvailabilities', envelope(cfg, `<GetProductAvailabilities xmlns="${SOAP_NS}"><partNumber>${xmlEscape(partNumber)}</partNumber></GetProductAvailabilities>`), fetchImpl);
  if (r.status === null) return { kind: 'error', detail: detailOf(r.text, cfg) };
  const fault = firstTag(r.text, 'faultstring');
  if (fault !== null) return PART_MISSING.test(fault) ? { kind: 'missing' } : { kind: 'error', detail: detailOf(fault, cfg) };
  if (r.status < 200 || r.status >= 300) return { kind: 'error', detail: `http=${r.status} ${detailOf(r.text, cfg)}` };
  const levels = [...r.text.matchAll(/<WarehouseLevels>([\s\S]*?)<\/WarehouseLevels>/g)].map((m) => m[1]!);
  if (!levels.length) return { kind: 'missing' };
  let onHand = 0; let available = 0;
  for (const l of levels) {
    const oh = readCount(l, 'OnHand'); const av = readCount(l, 'Available');
    if (oh === null || av === null) return { kind: 'error', detail: 'unreadable stock levels' };
    onHand += oh; available += av;
  }
  return { kind: 'found', partNumber: xmlUnescape(firstTag(levels[0]!, 'PartNumber') ?? partNumber), onHand, available };
}

// ── REST ─────────────────────────────────────────────────────────────────────────────────────────────────────────────
export class VeracoreApiError extends Error {
  constructor(message: string, readonly status: number | null) { super(message); this.name = 'VeracoreApiError'; }
}

let cachedToken: { key: string; token: string; expiresAt: number } | null = null;
/** Test-only: forget the cached API token. */
export function _clearVeracoreTokenForTest(): void { cachedToken = null; }

const TOKEN_MARGIN_MS = 24 * 3_600_000;

async function login(cfg: VeracoreConfig, fetchImpl: VeracoreFetch, now: number): Promise<string> {
  const key = `${cfg.baseUrl}|${cfg.username}|${cfg.systemId ?? ''}`;
  if (cachedToken && cachedToken.key === key && cachedToken.expiresAt - TOKEN_MARGIN_MS > now) return cachedToken.token;
  let res: Response;
  try {
    res = await fetchImpl(`${cfg.baseUrl}/VeraCore/Public.Api/api/Login`, {
      method: 'POST',
      headers: { 'content-type': 'application/json', accept: 'application/json' },
      body: JSON.stringify({ userName: cfg.username, password: cfg.password, ...(cfg.systemId ? { systemId: cfg.systemId } : {}) }),
      signal: AbortSignal.timeout(30_000),
      redirect: 'error',
    });
  } catch (e) {
    throw new VeracoreApiError(`login failed: ${detailOf(e instanceof Error ? e.message : 'network error', cfg)}`, null);
  }
  const body = (await res.json().catch(() => null)) as { token?: string; Token?: string; utcExpirationDate?: string; UtcExpirationDate?: string; error?: string; Error?: string } | null;
  const token = body?.token ?? body?.Token;
  if (!res.ok || !token) throw new VeracoreApiError(`login refused: http=${res.status} ${detailOf(String(body?.error ?? body?.Error ?? ''), cfg)}`, res.status);
  const exp = new Date(body?.utcExpirationDate ?? body?.UtcExpirationDate ?? '').getTime();
  cachedToken = { key, token, expiresAt: Number.isNaN(exp) ? now + 2 * TOKEN_MARGIN_MS : exp };
  return token;
}

async function restGet<T>(cfg: VeracoreConfig, path: string, query: Record<string, string | number>, fetchImpl: VeracoreFetch, now: number): Promise<T> {
  const qs = new URLSearchParams(Object.entries(query).map(([k, v]) => [k, String(v)])).toString();
  const url = `${cfg.baseUrl}/VeraCore/Public.Api${path}${qs ? `?${qs}` : ''}`;
  for (let attempt = 0; ; attempt++) {
    const token = await login(cfg, fetchImpl, now);
    let res: Response;
    try {
      res = await fetchImpl(url, { method: 'GET', headers: { authorization: `bearer ${token}`, accept: 'application/json' }, signal: AbortSignal.timeout(60_000), redirect: 'error' });
    } catch (e) {
      throw new VeracoreApiError(`${path} failed: ${detailOf(e instanceof Error ? e.message : 'network error', cfg)}`, null);
    }
    if (res.status === 401 && attempt === 0) { cachedToken = null; continue; }
    const bodyText = await res.text().catch(() => '');
    if (!res.ok) throw new VeracoreApiError(`${path} http=${res.status} ${detailOf(bodyText, cfg)}`, res.status);
    let parsed: unknown;
    try { parsed = JSON.parse(bodyText); } catch { throw new VeracoreApiError(`${path} returned a non-JSON body`, res.status); }
    const err = (parsed as { error?: unknown; Error?: unknown } | null)?.error ?? (parsed as { Error?: unknown } | null)?.Error;
    if (typeof err === 'string' && err.trim()) throw new VeracoreApiError(`${path}: ${detailOf(err, cfg)}`, res.status);
    return parsed as T;
  }
}

/** Case-insensitive property read: VeraCore's spec is camelCase, but .NET serialisers can answer PascalCase. */
export function pick(obj: unknown, key: string): unknown {
  if (!obj || typeof obj !== 'object') return undefined;
  const rec = obj as Record<string, unknown>;
  if (key in rec) return rec[key];
  const lower = key.toLowerCase();
  for (const k of Object.keys(rec)) if (k.toLowerCase() === lower) return rec[k];
  return undefined;
}

export async function getInventory(cfg: VeracoreConfig, fetchImpl: VeracoreFetch = fetch, now = Date.now()): Promise<Array<{ sku: string; available: number }>> {
  const body = await restGet<unknown>(cfg, '/api/GetInventory', {}, fetchImpl, now);
  const items = pick(body, 'inventory');
  if (!Array.isArray(items)) return [];
  return items.map((i) => ({ sku: text(pick(i, 'id')), available: Number(pick(i, 'available')) })).filter((i) => i.sku && Number.isFinite(i.available));
}

// ── packages -> tracking rows ────────────────────────────────────────────────────────────────────────────────────────
export function carrierLabel(raw: unknown): string | null {
  const c = text(raw);
  if (!c) return null;
  if (/usps|postal/i.test(c)) return 'USPS';
  if (/fed\s*ex|federal express/i.test(c)) return 'FedEx';
  if (/dhl/i.test(c)) return 'DHL';
  if (/\bups\b|united parcel/i.test(c)) return 'UPS';
  return c;
}

/** .NET's empty date (0001-01-01) means "not set". */
const dateSet = (v: string | null) => !!v && !v.startsWith('0001-');

/** The shipped packages in a GetOrderInfo reply: one per tracking number. A package counts once it has a ship date and
 *  a tracking number and has not been voided (a voided label is replaced by a new package). */
export function parseOrderPackages(xml: string): Array<{ tracking: string; carrier: string | null }> {
  const seen = new Set<string>();
  const out: Array<{ tracking: string; carrier: string | null }> = [];
  for (const m of xml.matchAll(/<PackagesType>([\s\S]*?)<\/PackagesType>/g)) {
    const pkg = m[1]!;
    const tracking = (firstTag(pkg, 'TrackingId') ?? '').replace(/\s+/g, '');
    if (!tracking || !dateSet(firstTag(pkg, 'DateShipped')) || dateSet(firstTag(pkg, 'DateVoided'))) continue;
    if (seen.has(tracking)) continue;
    seen.add(tracking);
    out.push({ tracking, carrier: carrierLabel(firstTag(pkg, 'Carrier')) });
  }
  return out;
}

export type OrderShipments = { kind: 'found'; packages: Array<{ tracking: string; carrier: string | null }> } | { kind: 'missing' } | { kind: 'error'; detail: string };

/** What VeraCore has shipped for one order (GetOrderInfo). 'missing' = VeraCore does not hold the order. */
export async function getOrderShipments(cfg: VeracoreConfig, code: string, fetchImpl: VeracoreFetch = fetch): Promise<OrderShipments> {
  const r = await soap(cfg, 'GetOrderInfo', envelope(cfg, `<GetOrderInfo xmlns="${SOAP_NS}">${el('orderId', code)}</GetOrderInfo>`), fetchImpl);
  if (r.status === null) return { kind: 'error', detail: detailOf(r.text, cfg) };
  const fault = firstTag(r.text, 'faultstring');
  if (fault !== null) return ORDER_MISSING.test(fault) ? { kind: 'missing' } : { kind: 'error', detail: detailOf(fault, cfg) };
  if (r.status >= 200 && r.status < 300 && /<(?:\w+:)?OrdHead[\s>]/.test(r.text)) return { kind: 'found', packages: parseOrderPackages(r.text) };
  return { kind: 'error', detail: `http=${r.status} ${detailOf(r.text, cfg)}` };
}
