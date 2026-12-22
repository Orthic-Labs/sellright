import { OpenAPIHono, createRoute, z } from '@hono/zod-openapi';
import { and, asc, desc, eq, isNull, or, sql } from 'drizzle-orm';
import { withStore } from '../db/client.js';
import { errJson } from '../lib/api-error.js';
import { resolveStore, resolveStoreForRequest, devDefaultStore, type StoreCtx } from '../store-context.js';
import { appKeyHeaderNames, deviceHeaderName, licenseHeaderName, firstHeader } from '../licensing/app-headers.js';
import { resolveStoreWithFallback } from '../licensing/app-store-fallback.js';
import * as s from '../db/schema.js';
import { activateLicenseOnDevice, deactivateDevice, findActivationByToken } from '../licensing/activations.js';
import { canAccessDownload, canDownloadRelease, canReceiveUpdate } from '../licensing/entitlements.js';
import { callEntitlementHook, entitlementProvider, withEntitlementVeto } from '../licensing/entitlement-provider.js';
import { bearerToken } from '../licensing/tokens.js';
import { signedDownloadPath, verifyDownloadSig, downloadSigningConfigured } from '../licensing/download-url.js';
import { isAllowedRedirectHost } from '../lib/redirect-allowlist.js';
import { trialExpiresAt } from '../licensing/trial.js';
import { enforcePreRoute, parseRequestExtensions, policyTrial } from '../licensing/entitlement-policy.js';
import { parseOfferedVersions } from '../licensing/sign.js';
import { mintLicense } from '../licensing/mint.js';
import { sendTrialKey } from '../email/dispatch.js';
import { J, errBody, guard, requireAdmin, requireStore, requireWrite, requirePermission } from './admin-helpers.js';
import { err as logErr } from '../lib/logger.js';
import { clientIp } from '../auth/rate-limit.js';
import { verifyTurnstileToken } from '../security/turnstile.js';
import { consumeTrialAttempt, consumeLicenseAction, consumeAppsIpAttempt } from './apps.limit.js';
import { turnstileSecret } from './contact.js';
import { createReadStream } from 'node:fs';
import { stat } from 'node:fs/promises';
import { resolve, sep } from 'node:path';
import { Readable } from 'node:stream';
import { env } from '../env.js';

// SEC-2: licensing/download/update routes previously fell back silently to
// DEV_DEFAULT_STORE ('damned') whenever x-store-slug was absent, bypassing
// the production host-routing guard enforced everywhere else. Route through
// the same production-guarded resolver: dev/CI keep working via its
// non-production DEV_DEFAULT_STORE fallback; production 404s instead of
// silently serving the default store.
async function store(c: { req: { header: (k: string) => string | undefined } }): Promise<StoreCtx> {
  return resolveStoreForRequest({
    storeSlugHeader: c.req.header('x-store-slug'),
    host: c.req.header('host'),
    forwardedHost: c.req.header('x-forwarded-host'),
  });
}

export const apps = new OpenAPIHono();

// ra-011: appKeyFromHost is intentionally NOT used on the public activate endpoint
// any more — kept for the update/release paths which are read-only and keyed by
// the activation token (not the license key), so host-header spoofing there
// cannot escalate privileges beyond what the bearer token allows.
function appKeyFromHost(host: string | undefined): string | null {
  const hostname = host?.split(':')[0]?.toLowerCase();
  if (!hostname || hostname === 'localhost' || hostname === '127.0.0.1') return null;
  const first = hostname.split('.')[0];
  if (!first || first === 'www' || first === 'api') return null;
  return first;
}

export async function publicAppStore(c: { req: { header: (k: string) => string | undefined } }, explicitApp?: string | null) {
  const appKey = explicitApp ?? firstHeader(c, appKeyHeaderNames()) ?? appKeyFromHost(c.req.header('host')) ?? devDefaultStore();
  // Extension seam (licensing/app-store-fallback.ts): env.APPS_FALLBACK_STORE_SLUG
  // unset (the default) rethrows on an unknown appKey, so this 404s exactly as
  // before this seam existed.
  return { appKey, st: await resolveStoreWithFallback(appKey, env.APPS_FALLBACK_STORE_SLUG) };
}

// ra-011: body.app is now REQUIRED on the public activate endpoint. We never
// fall back to Host-header-derived appKey here — an attacker controlling the
// Host header could otherwise pivot to any store's license namespace.
const PublicActivateIn = z.object({
  app: z.string().min(1),
  deviceId: z.string().min(1),
  licenseKey: z.string().min(1),
  version: z.string().optional(),
});

/** Client-offered entitlement token format versions (sign.ts capability negotiation). */
function offeredVersions(c: { req: { header: (k: string) => string | undefined } }): number[] | undefined {
  return parseOfferedVersions(c.req.header('x-entitlement-versions'));
}

/** Map a policy rejection on activate to the route's response (default policy never rejects). */
function activateRejection(c: { json: (b: unknown, s?: number) => Response }, reason: string): Response {
  return c.json({ ok: false, status: 'rejected_platform', message: reason }, 400);
}

apps.openapi(
  createRoute({
    method: 'post',
    path: '/v1/apps/{appKey}/licenses/activate',
    summary: 'Activate an app license on a device',
    request: {
      params: z.object({ appKey: z.string().min(1) }),
      // required: without it a request with no body skips validation (#503)
      body: { required: true, content: J(z.object({ licenseKey: z.string().min(1), deviceId: z.string().min(1), deviceLabel: z.string().optional() })) },
    },
    responses: {
      200: { description: 'Activated', content: J(z.object({ activated: z.boolean(), ok: z.boolean(), appKey: z.string(), status: z.string(), licenseId: z.string(), activationToken: z.string(), updatesUntil: z.string().nullable(), expiresAt: z.string().nullable(), seats: z.number().int() })) },
      404: { description: 'Not found', ...errBody },
      400: { description: 'Rejected by entitlement policy', ...errBody },
      409: { description: 'Seat limit reached', ...errBody },
      429: { description: 'Rate limited', ...errBody },
    },
  }),
  async (c) => {
    // Pre-route policy seam runs BEFORE store resolution, rate limit and any lookup (legacy guard order).
    const rawBody = await c.req.json().catch(() => ({}));
    const ext = parseRequestExtensions('activate', rawBody);
    enforcePreRoute({ path: 'activate', rawBody, ext, header: (n) => c.req.header(n) });
    const ip = clientIp(c);
    const ipRetry = await consumeAppsIpAttempt('activate', ip);
    if (ipRetry > 0) return errJson(c, 429, 'RATE_LIMITED', `too many attempts — try again in ${ipRetry}s`, { retryAfter: ipRetry });
    const st = await store(c);
    const { appKey } = c.req.valid('param');
    const { licenseKey, deviceId, deviceLabel } = c.req.valid('json');
    const retry = await consumeLicenseAction(ip, licenseKey);
    if (retry > 0) return errJson(c, 429, 'RATE_LIMITED', `too many attempts — try again in ${retry}s`, { retryAfter: retry });
    const out = await withStore(st.id, (tx) => activateLicenseOnDevice(tx, { storeId: st.id, appKey, licenseKey, deviceId, deviceLabel, ext }));
    if (out.kind === 'notfound') return errJson(c, 404, 'LICENSE_NOT_FOUND', 'license not found');
    if (out.kind === 'rejected_platform') return errJson(c, 400, 'REJECTED_PLATFORM', out.reason);
    if (out.kind === 'full') return errJson(c, 409, 'SEAT_LIMIT_REACHED', 'license seat limit reached');
    return c.json({
      activated: true,
      ok: true,
      appKey,
      status: out.lic.status,
      licenseId: out.lic.id,
      activationToken: out.activationToken,
      updatesUntil: out.lic.updatesUntil?.toISOString() ?? null,
      expiresAt: out.lic.expiresAt?.toISOString() ?? null,
      seats: out.lic.seats,
    }, 200);
  },
);

// ra-011: body.app is required — PublicActivateIn.parse will throw (400) if omitted.
// We pass body.app directly into publicAppStore so the store is always caller-supplied,
// never derived from the Host header.
//
// Entitlements seam: a registered provider's `onActivate` hook runs INSIDE the
// same transaction as the activation upsert (licensing/entitlement-provider.ts).
// It may add response fields (e.g. a signed offline entitlement token) or
// veto the activation — a veto rolls the activation back too. No provider
// registered => identical behavior to before this seam existed.
// Alias handlers: ONE handler serves both paths, so the policy (and every
// response byte) is identical on /api/ and /v1/ (COMPAT C5 alias parity).
apps.on('POST', ['/api/licenses/activate', '/v1/licenses/activate'], async (c) => withEntitlementVeto(c, async () => {
  const rawBody = await c.req.json();
  const body = PublicActivateIn.parse(rawBody);
  const ext = parseRequestExtensions('activate', rawBody);
  enforcePreRoute({ path: 'activate', rawBody, ext, header: (n) => c.req.header(n) });
  const offered = offeredVersions(c);
  const ip = clientIp(c);
  const ipRetry = await consumeAppsIpAttempt('activate', ip);
  if (ipRetry > 0) { c.header('Retry-After', String(ipRetry)); return c.json({ ok: false, status: 'rate_limited', message: `too many attempts — try again in ${ipRetry}s` }, 429); }
  // SEC: throttle per (ip, licenseKey) — blunts key-guessing/credential
  // stuffing against the activation endpoint without penalizing an
  // unrelated caller who happens to share an IP (NAT/office/VPN).
  const retry = await consumeLicenseAction(ip, body.licenseKey);
  if (retry > 0) { c.header('Retry-After', String(retry)); return c.json({ ok: false, status: 'rate_limited', message: `too many attempts — try again in ${retry}s` }, 429); }
  const { appKey, st } = await publicAppStore(c, body.app);
  const result = await withStore(st.id, async (tx) => {
    const activation = await activateLicenseOnDevice(tx, {
      storeId: st.id,
      appKey,
      licenseKey: body.licenseKey,
      deviceId: body.deviceId,
      deviceLabel: body.version ? `app ${body.version}` : null,
      ext,
    });
    if (activation.kind !== 'ok') return { activation, fields: null };
    // Not caught here — a veto (or any other throw) must propagate out of
    // this withStore callback uncaught so the transaction rolls back.
    const fields = await callEntitlementHook(entitlementProvider()?.onActivate, tx, {
      storeId: st.id,
      appKey,
      license: activation.lic,
      activationId: activation.activationId,
      activationToken: activation.activationToken,
      deviceId: body.deviceId,
      now: new Date(),
      ext,
      offeredVersions: offered,
    });
    return { activation, fields };
  });
  const { activation } = result;
  if (activation.kind === 'notfound') return c.json({ ok: false, status: 'not_found', message: 'License not found or inactive' }, 404);
  if (activation.kind === 'rejected_platform') return activateRejection(c, activation.reason);
  if (activation.kind === 'full') return c.json({ ok: false, status: 'seat_limit_reached', message: 'License device limit reached' }, 409);
  return c.json({
    ok: true,
    status: activation.lic.status,
    licenseId: activation.lic.id,
    activationToken: activation.activationToken,
    updatesUntil: activation.lic.updatesUntil?.toISOString() ?? null,
    message: 'Activated',
    ...(result.fields ?? {}),
  }, 200);
}));

// POST /api/licenses/refresh (also /v1/) — re-validate an activated device and
// return its current status. This is what makes the server the authority: the
// client calls it on launch + on a cadence, so a revoked/expired/refunded
// license (findActivationByToken returns null for any non-active license)
// drops the app's entitlement at the next refresh.
//
// Entitlements seam: a registered provider's `onRefresh` hook runs inside the
// same transaction and may add fields (e.g. a re-signed offline entitlement
// token) or veto the refresh. No provider registered => the generic
// status-only response below, unchanged by this seam's existence.
const RefreshIn = z.object({
  app: z.string().min(1),
  activationToken: z.string().min(1),
  deviceId: z.string().min(1).optional(),
});

apps.on('POST', ['/api/licenses/refresh', '/v1/licenses/refresh'], async (c) => withEntitlementVeto(c, async () => {
  const rawBody = await c.req.json();
  const body = RefreshIn.parse(rawBody);
  const ext = parseRequestExtensions('refresh', rawBody);
  const offered = offeredVersions(c);
  const ip = clientIp(c);
  // SEC: throttle per (ip, activationToken) — same rationale as activate.
  const retry = await consumeLicenseAction(ip, body.activationToken);
  if (retry > 0) { c.header('Retry-After', String(retry)); return c.json({ ok: false, status: 'rate_limited', message: `too many attempts — try again in ${retry}s` }, 429); }
  const { appKey, st } = await publicAppStore(c, body.app);
  const result = await withStore(st.id, async (tx) => {
    const activation = await findActivationByToken(tx, { appKey, activationToken: body.activationToken, deviceId: body.deviceId, path: 'refresh', ext });
    if (!activation) return { activation: null, fields: null };
    const fields = await callEntitlementHook(entitlementProvider()?.onRefresh, tx, {
      storeId: st.id,
      appKey,
      license: activation.license,
      activationId: activation.activationId,
      deviceId: body.deviceId ?? null,
      now: new Date(),
      ext,
      offeredVersions: offered,
    });
    return { activation, fields };
  });
  if (!result.activation) {
    // Unknown token, wrong device, or the license is revoked/expired — the app drops entitlement.
    return c.json({ ok: false, status: 'invalid', message: 'License is no longer active' }, 200);
  }
  const lic = result.activation.license;
  return c.json({
    ok: true,
    status: lic.status,
    licenseId: lic.id,
    updatesUntil: lic.updatesUntil?.toISOString() ?? null,
    expiresAt: lic.expiresAt?.toISOString() ?? null,
    ...(result.fields ?? {}),
  }, 200);
}));

// POST /api/licenses/deactivate (also /v1/) — free this device's seat
// (app-generic, app from body.app). Idempotent: an unknown/already-removed
// token still returns ok so the client can clear local state unconditionally.
//
// Entitlements seam: a registered provider's `onDeactivate` hook runs BEFORE
// the row is removed, inside the same transaction, and may add fields or
// veto the deactivation (e.g. to block it during a support hold) — a veto
// means the seat is NOT freed. No provider registered => the row is removed
// unconditionally, unchanged by this seam's existence.
const DeactivateIn = z.object({ app: z.string().min(1), activationToken: z.string().min(1) });

apps.on('POST', ['/api/licenses/deactivate', '/v1/licenses/deactivate'], async (c) => withEntitlementVeto(c, async () => {
  const body = DeactivateIn.parse(await c.req.json());
  const ip = clientIp(c);
  // SEC: throttle per (ip, activationToken) — same rationale as activate.
  const retry = await consumeLicenseAction(ip, body.activationToken);
  if (retry > 0) { c.header('Retry-After', String(retry)); return c.json({ ok: false, status: 'rate_limited', message: `too many attempts — try again in ${retry}s` }, 429); }
  const { appKey, st } = await publicAppStore(c, body.app);
  const result = await withStore(st.id, async (tx) => {
    // Hook runs BEFORE the row is removed; a veto (thrown, not returned)
    // rolls back the whole transaction, so the seat is never freed.
    const fields = await callEntitlementHook(entitlementProvider()?.onDeactivate, tx, {
      storeId: st.id,
      appKey,
      activationToken: body.activationToken,
    });
    await deactivateDevice(tx, { appKey, activationToken: body.activationToken });
    return { fields };
  });
  return c.json({ ok: true, ...(result.fields ?? {}) }, 200);
}));

// POST /api/licenses/trial (also /v1/) — request a free trial Pro license KEY
// by email. Mints a normal Pro license (tier=pro, source=admin) tied to the
// email and EMAILS the key. The key is NOT in the response, so a junk email
// that never receives it can't activate. The app then activates the key via
// the standard /licenses/activate flow (device-seat-bound, signed token,
// auto-expiry). Idempotent per (app, email): the same email always gets the
// SAME key + expiry — no restart. Seat count is a generic per-trial default;
// an app whose registered device policy uses pooled seats (device-policy.ts
// `pooledSeats`) has mintLicense force it to 0 automatically, so the pool
// caps — not this flat count — are authoritative.
//
// Entitlements seam: a registered provider's `onTrial` hook runs inside the
// same transaction, after the license is resolved (freshly minted, or an
// existing valid trial found for resend) and before the key is emailed. It
// may add response fields or veto issuance entirely — a veto rolls back the
// customer/license rows created this call. No provider registered => the
// generic sent/trial_used response below, unchanged by this seam's existence.
// Policy-declared request extensions (e.g. `platform`) are validated by
// parseRequestExtensions('trial', ...) — the engine's wire schema stays generic.
const TrialRequestIn = z.object({ app: z.string().min(1), email: z.string().email(), turnstileToken: z.string().optional() });
const TRIAL_SEATS = 2;

apps.on('POST', ['/api/licenses/trial', '/v1/licenses/trial'], async (c) => withEntitlementVeto(c, async () => {
  const rawBody = await c.req.json();
  const body = TrialRequestIn.parse(rawBody);
  const ext = parseRequestExtensions('trial', rawBody);
  const email = body.email.trim().toLowerCase();
  const ip = clientIp(c);

  // SEC: trial mints a real license + sends mail per call — throttle per
  // (ip, email) BEFORE resolving the store / touching the DB.
  const retry = await consumeTrialAttempt(ip, email);
  if (retry > 0) { c.header('Retry-After', String(retry)); return c.json({ ok: false, status: 'rate_limited', message: `too many attempts — try again in ${retry}s` }, 429); }

  const { appKey, st } = await publicAppStore(c, body.app);

  // SEC: fail-closed Turnstile when the resolved store has a secret
  // configured (same contract as contact.ts) — off entirely when it doesn't.
  const turnstileOk = await verifyTurnstileToken({ secret: turnstileSecret(st.config), token: body.turnstileToken, remoteIp: ip });
  if (!turnstileOk) return c.json({ ok: false, status: 'verification_failed', message: 'security verification failed — please try again' }, 403);

  const minted = await withStore(st.id, async (tx) => {
    // find-or-create the customer for this email (unique per store)
    const found = await tx.select({ id: s.customer.id })
      .from(s.customer)
      .where(and(eq(s.customer.storeId, st.id), eq(s.customer.email, email)))
      .limit(1)
      .for('no key update'); // requests for one address take turns, so only the first can mint
    let customerId = found[0]?.id;
    if (!customerId) {
      const created = await tx.insert(s.customer)
        .values({ storeId: st.id, email })
        .onConflictDoNothing({ target: [s.customer.storeId, s.customer.email] })
        .returning({ id: s.customer.id });
      customerId = created[0]?.id;
      if (!customerId) {
        const reread = await tx.select({ id: s.customer.id })
          .from(s.customer)
          .where(and(eq(s.customer.storeId, st.id), eq(s.customer.email, email)))
          .limit(1)
          .for('no key update');
        customerId = reread[0]?.id;
      }
    }
    if (!customerId) return null;

    // dedup: this customer's own trial for this app, the oldest when there are several. The query names the trial itself:
    // a customer can hold other admin-sourced licences, and looking at one of those would grant a new trial (#503).
    const [priorTrial] = await tx.select({
      key: s.license.licenseKey,
      expiresAt: s.license.expiresAt,
      metadata: s.license.metadata,
    })
      .from(s.license)
      .where(and(
        eq(s.license.storeId, st.id),
        eq(s.license.customerId, customerId),
        eq(s.license.appKey, appKey),
        eq(s.license.source, 'admin'),
        sql`${s.license.metadata}->>'kind' = 'trial'`,
      ))
      .orderBy(asc(s.license.createdAt), asc(s.license.id))
      .limit(1);
    if (priorTrial) {
      if (priorTrial.expiresAt && priorTrial.expiresAt <= new Date()) {
        return { kind: 'expired' as const };
      }
      // Not caught here — a veto must propagate out of this withStore
      // callback uncaught so the transaction (customer find-or-create, any
      // hook-side writes) rolls back.
      // The PERSISTED trial metadata (not the new request) decides the resend term.
      const resend = policyTrial({ storeId: st.id, appKey, email, outcome: 'resend', priorMetadata: priorTrial.metadata, ext, now: new Date() });
      const fields = await callEntitlementHook(entitlementProvider()?.onTrial, tx, {
        storeId: st.id, appKey, email, licenseKey: priorTrial.key, customerId, outcome: 'resend',
      });
      return { kind: 'resend' as const, key: priorTrial.key, days: resend.days, fields };
    }

    // mint a fresh trial Pro license
    const start = policyTrial({ storeId: st.id, appKey, email, outcome: 'start', priorMetadata: null, ext, now: new Date() });
    const ends = trialExpiresAt(new Date(), start.days);
    const { licenseKey } = await mintLicense(tx, {
      storeId: st.id,
      appKey,
      seats: TRIAL_SEATS,
      updatesUntil: ends,
      expiresAt: ends,
      customerId,
      metadata: { tier: 'pro', kind: 'trial', ...(start.metadata ?? {}) },
      issuedBy: 'trial-self-serve',
      reason: `${start.days}-day self-serve Pro trial`,
    });
    // A veto here rolls back the customer row (if newly created) AND the
    // freshly-minted license — never a half-issued trial.
    const fields = await callEntitlementHook(entitlementProvider()?.onTrial, tx, {
      storeId: st.id, appKey, email, licenseKey, customerId, outcome: 'issued',
    });
    return { kind: 'issued' as const, key: licenseKey, days: start.days, fields };
  });

  if (!minted) return c.json({ ok: false, status: 'error', message: 'Could not start trial' }, 500);
  if (minted.kind === 'expired') {
    return c.json({
      ok: false,
      status: 'trial_used',
      message: 'This email has already used its free trial.',
    }, 409);
  }

  // Send the key AFTER the tx (best-effort). The user must RECEIVE it to activate —
  // that's what keeps throwaway emails from minting a working trial.
  try {
    await sendTrialKey({ name: st.name, currency: st.currency, appKey, config: st.config, storeId: st.id }, email, {
      key: minted.key,
      days: minted.days,
    });
  } catch {
    /* delivery failure is logged in the mailer; the user can re-request (same key) */
  }
  return c.json({
    ok: true,
    status: 'sent',
    message: `Check your email for your ${minted.days}-day Pro key.`,
    ...(minted.fields ?? {}),
  }, 200);
}));

apps.get('/releases/latest.json', async (c) => {
  const activationToken = bearerToken(c.req.header('authorization')) ?? c.req.header(licenseHeaderName());
  if (!activationToken) return c.json({ ok: false, message: 'Missing activation token' }, 401);

  // Require an explicit app identifier — never fall back to DEV_DEFAULT_STORE /
  // Host-header derivation here (mirrors the /api/licenses/activate hardening).
  const explicitApp = firstHeader(c, appKeyHeaderNames());
  if (!explicitApp) return c.json({ ok: false, message: 'Missing app identifier' }, 400);
  const { appKey, st } = await publicAppStore(c, explicitApp);
  const deviceId = c.req.header(deviceHeaderName());
  const channel = c.req.query('channel') ?? 'stable';
  const platform = c.req.query('platform') ?? undefined;

  const out = await withStore(st.id, async (tx) => {
    const activation = await findActivationByToken(tx, { appKey, activationToken, deviceId, path: 'update_feed' });
    if (!activation) return { kind: 'unauthorized' as const };
    if (!canReceiveUpdate(activation.license)) return { kind: 'ineligible' as const };
    const [release] = await tx
      .select()
      .from(s.appRelease)
      .where(and(
        eq(s.appRelease.appKey, appKey),
        eq(s.appRelease.channel, channel),
        platform ? or(eq(s.appRelease.platform, platform), isNull(s.appRelease.platform)) : undefined,
      ))
      .orderBy(desc(s.appRelease.publishedAt), desc(s.appRelease.id))
      .limit(1);
    if (!release) return { kind: 'norelease' as const };
    return { kind: 'ok' as const, release };
  });

  if (out.kind === 'unauthorized') return c.json({ ok: false, message: 'Invalid activation token' }, 401);
  if (out.kind === 'ineligible') return c.json({ ok: false, message: 'Updates expired' }, 403);
  if (out.kind === 'norelease') return c.json({ ok: false, message: 'No release available' }, 404);
  return c.json(out.release.manifest as object, 200);
});

apps.openapi(
  createRoute({
    method: 'get',
    path: '/v1/apps/{appKey}/updates/latest',
    summary: 'Return latest app update manifest when the license is eligible',
    request: {
      params: z.object({ appKey: z.string().min(1) }),
      // ra-006: licenseKey is no longer accepted as a query param (proxy/CDN logging).
      // Clients MUST send it as: Authorization: Bearer <licenseKey>
      // CLIENT CONTRACT CHANGE: remove licenseKey from query; add Authorization header.
      query: z.object({
        channel: z.string().default('stable'),
        platform: z.string().optional(),
      }),
    },
    responses: {
      200: { description: 'Eligibility + manifest', content: J(z.object({ eligible: z.boolean(), reason: z.string().optional(), manifest: z.any().optional(), version: z.string().optional() })) },
      401: { description: 'Missing or invalid license key', ...errBody },
      404: { description: 'Not found', ...errBody },
      429: { description: 'Rate limited', ...errBody },
    },
  }),
  async (c) => {
    const ipRetry = await consumeAppsIpAttempt('updates', clientIp(c));
    if (ipRetry > 0) return errJson(c, 429, 'RATE_LIMITED', `too many attempts — try again in ${ipRetry}s`, { retryAfter: ipRetry });
    const st = await store(c);
    const { appKey } = c.req.valid('param');
    // ra-006: read license key from Authorization: Bearer header only.
    const licenseKey = bearerToken(c.req.header('authorization'));
    if (!licenseKey) return errJson(c, 401, 'LICENSE_KEY_MISSING', 'Missing license key — provide Authorization: Bearer <licenseKey>');
    const { channel, platform } = c.req.valid('query');
    const out = await withStore(st.id, async (tx) => {
      const [lic] = await tx.select().from(s.license).where(and(eq(s.license.licenseKey, licenseKey), eq(s.license.appKey, appKey))).limit(1);
      if (!lic) return { kind: 'notfound' as const };
      if (!canReceiveUpdate(lic)) return { kind: 'ineligible' as const };
      const [release] = await tx
        .select()
        .from(s.appRelease)
        .where(and(
          eq(s.appRelease.appKey, appKey),
          eq(s.appRelease.channel, channel),
          platform ? or(eq(s.appRelease.platform, platform), isNull(s.appRelease.platform)) : undefined,
        ))
        .orderBy(desc(s.appRelease.publishedAt), desc(s.appRelease.id))
        .limit(1);
      if (!release) return { kind: 'norelease' as const };
      return { kind: 'ok' as const, release };
    });
    if (out.kind === 'notfound') return errJson(c, 404, 'LICENSE_NOT_FOUND', 'license not found');
    if (out.kind === 'ineligible') return c.json({ eligible: false, reason: 'updates_expired' }, 200);
    if (out.kind === 'norelease') return c.json({ eligible: false, reason: 'no_release' }, 200);
    return c.json({ eligible: true, version: out.release.version, manifest: out.release.manifest }, 200);
  },
);

apps.openapi(
  createRoute({
    method: 'get',
    path: '/v1/apps/{appKey}/downloads/{artifactKey}',
    summary: 'Return a licensed digital download artifact',
    request: {
      params: z.object({ appKey: z.string().min(1), artifactKey: z.string().min(1) }),
      // ra-006: licenseKey is no longer accepted as a query param (proxy/CDN logging).
      // Clients MUST send it as: Authorization: Bearer <licenseKey>
      // CLIENT CONTRACT CHANGE: remove licenseKey from query; add Authorization header.
      query: z.object({}),
    },
    responses: {
      200: { description: 'Download artifact', content: J(z.object({ artifactKey: z.string(), url: z.string(), sha256: z.string().nullable(), sizeBytes: z.number().int().nullable() })) },
      401: { description: 'Missing or invalid license key', ...errBody },
      403: { description: 'Not entitled', ...errBody },
      404: { description: 'Not found', ...errBody },
      429: { description: 'Rate limited', ...errBody },
      503: { description: 'Downloads not configured (DOWNLOAD_URL_SECRET unset)', ...errBody },
    },
  }),
  async (c) => {
    const ipRetry = await consumeAppsIpAttempt('downloads', clientIp(c));
    if (ipRetry > 0) return errJson(c, 429, 'RATE_LIMITED', `too many attempts — try again in ${ipRetry}s`, { retryAfter: ipRetry });
    const st = await store(c);
    const { appKey, artifactKey } = c.req.valid('param');
    // ra-006: read license key from Authorization: Bearer header only.
    const licenseKey = bearerToken(c.req.header('authorization'));
    if (!licenseKey) return errJson(c, 401, 'LICENSE_KEY_MISSING', 'Missing license key — provide Authorization: Bearer <licenseKey>');
    const out = await withStore(st.id, async (tx) => {
      const [lic] = await tx.select().from(s.license).where(and(eq(s.license.licenseKey, licenseKey), eq(s.license.appKey, appKey))).limit(1);
      if (!lic) return { kind: 'notfound' as const };
      if (!canAccessDownload(lic)) return { kind: 'forbidden' as const };
      const candidates = await tx
        .select({
          artifactKey: s.downloadArtifact.artifactKey,
          path: s.downloadArtifact.path,
          sha256: s.downloadArtifact.sha256,
          sizeBytes: s.downloadArtifact.sizeBytes,
          releaseId: s.downloadArtifact.appReleaseId,
          publishedAt: s.appRelease.publishedAt,
        })
        .from(s.downloadArtifact)
        .innerJoin(s.appRelease, eq(s.appRelease.id, s.downloadArtifact.appReleaseId))
        .where(and(eq(s.downloadArtifact.artifactKey, artifactKey), eq(s.appRelease.appKey, appKey)))
        .orderBy(desc(s.appRelease.publishedAt), desc(s.appRelease.id))
        .limit(50);
      if (!candidates.length) return { kind: 'notfound' as const };
      // The update window applies to downloads too: only a build published within it may be fetched.
      const artifact = candidates.find((a) => canDownloadRelease(lic, a.publishedAt));
      if (!artifact) return { kind: 'window_ended' as const };
      return { kind: 'ok' as const, artifact };
    });
    if (out.kind === 'forbidden') return errJson(c, 403, 'LICENSE_NOT_ACTIVE', 'license is not active');
    if (out.kind === 'window_ended') return errJson(c, 403, 'LICENSE_NOT_ACTIVE', 'license update window has ended for this release');
    if (out.kind === 'notfound') return errJson(c, 404, 'DOWNLOAD_NOT_FOUND', 'download not found');
    // ra-005: hand back a short-lived HMAC-signed URL (15 min) to the streaming
    // /v1/dl route instead of the permanent artifact path. Fail loud if the signing
    // secret isn't set — never emit an unsigned permanent link.
    if (!downloadSigningConfigured()) return errJson(c, 503, 'DOWNLOADS_NOT_CONFIGURED', 'downloads are not configured for this store');
    c.header('Cache-Control', 'no-store');
    return c.json({
      artifactKey: out.artifact.artifactKey,
      url: signedDownloadPath(st.id, out.artifact.artifactKey, undefined, out.artifact.releaseId),
      sha256: out.artifact.sha256,
      sizeBytes: out.artifact.sizeBytes,
    }, 200);
  },
);

// GET /v1/dl/{artifactKey} — fetch a signed, short-lived download. The signature
// (issued by the license-gated /downloads endpoint above) IS the capability here,
// so there is no license re-check. Streams from the PRIVATE DOWNLOAD_DIR — never
// the nginx-served /assets path — so a leaked link expires in minutes and the
// underlying file is not independently reachable.
apps.get('/v1/dl/:artifactKey', async (c) => {
  const artifactKey = c.req.param('artifactKey');
  const storeId = c.req.query('store') ?? '';
  const exp = Number(c.req.query('exp'));
  const sig = c.req.query('sig') ?? '';
  const releaseId = c.req.query('rel') || undefined;
  const uuid = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
  if (!uuid.test(storeId) || (releaseId !== undefined && !uuid.test(releaseId)) || !verifyDownloadSig(storeId, artifactKey, exp, sig, releaseId)) {
    return errJson(c, 403, 'DOWNLOAD_LINK_INVALID', 'invalid or expired download link');
  }
  // storeId (and releaseId, when present) are signed, so trusting them for the RLS scope and the lookup is safe.
  // A release-bound link resolves only that release's artifact. A link issued before release binding (no `rel`) is
  // honoured until it expires, but only while exactly one release carries this artifactKey: otherwise it could
  // resolve to a different release than the one entitlement was checked for.
  const artifact = await withStore(storeId, async (tx) => {
    const rows = await tx.select({ path: s.downloadArtifact.path })
      .from(s.downloadArtifact)
      .where(releaseId
        ? and(eq(s.downloadArtifact.artifactKey, artifactKey), eq(s.downloadArtifact.appReleaseId, releaseId))
        : eq(s.downloadArtifact.artifactKey, artifactKey))
      .limit(2);
    return rows.length === 1 ? rows[0]! : null;
  });
  if (!artifact) return errJson(c, 404, 'DOWNLOAD_NOT_FOUND', 'not found');
  c.header('Cache-Control', 'no-store');
  // External storage (S3/CDN) can't be streamed by us — redirect (best-effort;
  // prefer a local DOWNLOAD_DIR path for full protection). SEC-4: only redirect
  // to an operator-allowlisted host — artifact.path is admin/staff-supplied, and
  // without this check a release could point a signed download link from the
  // legitimate domain at an attacker-controlled host (malware-delivery phishing).
  if (/^https?:\/\//i.test(artifact.path)) {
    if (isAllowedRedirectHost(artifact.path, env.ARTIFACT_EXTERNAL_HOST_ALLOWLIST)) {
      return c.redirect(artifact.path, 302);
    }
    logErr.error('SEC-4 rejected redirect', undefined, { artifactHost: artifact.path });
    return errJson(c, 502, 'DOWNLOAD_UNAVAILABLE', 'download is not available');
  }
  // Local file: resolve under DOWNLOAD_DIR with a traversal guard, then stream.
  const baseDir = resolve(env.DOWNLOAD_DIR);
  const filePath = resolve(baseDir, artifact.path);
  if (filePath !== baseDir && !filePath.startsWith(baseDir + sep)) return errJson(c, 404, 'DOWNLOAD_NOT_FOUND', 'not found');
  try {
    const info = await stat(filePath);
    if (!info.isFile()) return errJson(c, 404, 'DOWNLOAD_NOT_FOUND', 'not found');
    c.header('Content-Type', 'application/octet-stream');
    c.header('Content-Length', String(info.size));
    c.header('Content-Disposition', `attachment; filename="${artifactKey.replace(/[^\w.\-]/g, '_')}"`);
    return c.body(Readable.toWeb(createReadStream(filePath)) as unknown as ReadableStream);
  } catch {
    return errJson(c, 404, 'DOWNLOAD_NOT_FOUND', 'not found');
  }
});

apps.openapi(
  createRoute({
    method: 'get',
    path: '/v1/admin/apps/releases',
    summary: 'List app releases',
    request: { query: z.object({ appKey: z.string().optional(), channel: z.string().optional() }) },
    responses: { 200: { description: 'Releases', content: J(z.object({ items: z.array(z.unknown()) })) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const { appKey, channel } = c.req.valid('query');
    const items = await withStore(st.storeId, async (tx) => tx
      .select({ id: s.appRelease.id, appKey: s.appRelease.appKey, version: s.appRelease.version, channel: s.appRelease.channel, platform: s.appRelease.platform, publishedAt: s.appRelease.publishedAt })
      .from(s.appRelease)
      .where(and(appKey ? eq(s.appRelease.appKey, appKey) : undefined, channel ? eq(s.appRelease.channel, channel) : undefined))
      .orderBy(desc(s.appRelease.publishedAt), desc(s.appRelease.id))
      .limit(100));
    return c.json({ items: items.map((i) => ({ ...i, publishedAt: i.publishedAt.toISOString() })) }, 200);
  }),
);
