/**
 * One-click install: setup checklist + Publish readiness gate + recovery-kit
 * download (plan §1.5/§1.10). System operations here (recovery-kit download)
 * require installation-admin authority (requireInstallationAdmin) — separate
 * from, and never satisfied by, per-store 'owner'.
 */
import { OpenAPIHono, createRoute, z } from '@hono/zod-openapi';
import { and, eq } from 'drizzle-orm';
import { withStore } from '../db/client.js';
import * as s from '../db/schema.js';
import { env, getEnvSource } from '../env.js';
import { getAdminCredentialsById, getRecoveryKitDownloadedAt, markRecoveryKitDownloaded } from '../auth/admin-staff.js';
import { markStepUpVerifiedIfCurrent } from '../auth/admin-session.js';
import { verifyLoginFactor } from '../auth/second-factor.js';
import { adminPasskeyCount } from '../auth/admin-auth-challenge.js';
import { clientIp, reserveAdminAuthAttempt, clearAdminAuthFailures } from '../auth/rate-limit.js';
import { isEnvManaged } from '../security/settings-resolver.js';
// Recovery exports use the same parsed master key as secret-crypto; optional
// kit identity comes from that engine's resolved source, including explicit SDK config.
import { configuredGatewayAccount } from '../payments/gateway-account.js';
import { stripeCreds } from '../payments/stripe.js';
import { HttpError, J, errBody, guard, requireAdmin, requireHuman, requireInstallationAdmin, requireStepUp, requireStepUpEpoch, requireStore, requireWrite, verifyAdminPassword } from './admin-helpers.js';
import { mutateStoreConfig } from './admin-settings.js';
import { CANARY_CHANNELS, CANARY_EMAIL_KINDS, emitHealthCanary, reserveCanaryEmit } from '../canary/health-canary.js';

export const adminSystem = new OpenAPIHono();

interface ReadinessItem { ok: boolean; detail: string }
interface Readiness {
  products: ReadinessItem;
  domain: ReadinessItem;
  payments: ReadinessItem;
  email: ReadinessItem;
  shippingAndTax: ReadinessItem;
  recoveryKit: ReadinessItem;
  offSiteBackup: ReadinessItem;
}

const LIVE_MODE: Record<'stripe' | 'nmi' | 'sezzle', string> = { stripe: 'live', nmi: 'live', sezzle: 'production' };

function paymentsLiveVerified(storeId: string, config: Record<string, unknown>): boolean {
  const payments = (config.payments as Record<string, Record<string, { verifiedAt?: string }>> | undefined) ?? {};
  for (const [provider, mode] of Object.entries(LIVE_MODE) as Array<[keyof typeof LIVE_MODE, string]>) {
    if (payments[provider]?.[mode]?.verifiedAt) return true;
    if (provider === 'stripe') {
      if (isEnvManaged(stripeCreds('live').secretKey)) return true;
      continue;
    }
    // NMI/Sezzle env-managed: a GATEWAY_ACCOUNTS_JSON profile exists for this
    // store+method (configuredGatewayAccount throws otherwise) — an operator
    // who wired that up already trusts it, same as admin-payment-settings.ts's
    // own envManaged check.
    try { configuredGatewayAccount(storeId, provider, config); return true; } catch { /* not env-managed */ }
  }
  return false;
}

/**
 * Shared by GET /checklist (informational) and PATCH /settings/publish (the
 * actual gate — see admin-settings.ts) so the two can never drift apart.
 */
export async function computeReadiness(storeId: string, installationAdminId: string | null): Promise<Readiness> {
  const [{ hasProduct, config, hasShippingMethod, taxRate }] = await withStore(storeId, async (tx) => {
    const [row] = await tx.select({ config: s.store.config, taxRate: s.store.taxRate }).from(s.store).where(eq(s.store.id, storeId)).limit(1);
    const [prod] = await tx.select({ id: s.product.id }).from(s.product).where(and(eq(s.product.storeId, storeId), eq(s.product.status, 'active'))).limit(1);
    const [ship] = await tx.select({ id: s.shippingMethod.id }).from(s.shippingMethod).where(eq(s.shippingMethod.storeId, storeId)).limit(1);
    return [{ hasProduct: !!prod, config: (row?.config as Record<string, unknown>) ?? {}, hasShippingMethod: !!ship, taxRate: row?.taxRate ?? 0 }];
  });

  const emailOk = isEnvManaged(env.SMTP_HOST) || !!(config.email as { verifiedAt?: string } | undefined)?.verifiedAt;
  const hostnames = (config as { hostnames?: unknown }).hostnames;
  const domainConfigured = Array.isArray(hostnames) && hostnames.length > 0;
  const checklist = (config.checklist as { offsiteBackupConfirmed?: boolean } | undefined) ?? {};

  const recoveryKitOk = installationAdminId ? !!(await getRecoveryKitDownloadedAt(installationAdminId)) : false;

  return {
    products: { ok: hasProduct, detail: hasProduct ? 'At least one active product' : 'No active products yet' },
    // No domain/TLS automation has shipped yet (plan §1.8/WS-D — pending the
    // Caddy IP-certificate spike), so this is deliberately never a publish
    // blocker: a configured hostname is nice-to-know, everything else is
    // "manual" — the owner is trusted to have DNS/TLS sorted outside SellRight.
    domain: domainConfigured
      ? { ok: true, detail: 'Hostname configured' }
      : { ok: true, detail: 'Manual — no domain automation yet; configure DNS/TLS yourself' },
    payments: paymentsLiveVerified(storeId, config)
      ? { ok: true, detail: 'A live payment method is verified' }
      : { ok: false, detail: 'No live payment method has passed Test connection yet' },
    email: { ok: emailOk, detail: emailOk ? 'Email delivery verified' : 'Send a test email to verify' },
    shippingAndTax: hasShippingMethod || taxRate > 0
      ? { ok: true, detail: 'Shipping or tax is configured' }
      : { ok: false, detail: 'No shipping method or tax rate configured yet' },
    recoveryKit: { ok: recoveryKitOk, detail: recoveryKitOk ? 'Downloaded' : 'Not downloaded yet' },
    // Off-site backup is entirely host-side (deploy/.env's SELLRIGHT_S3_*/
    // rclone remote, consumed by `sellright backup --offsite` — see
    // deploy/sellright.sh); the API has no way to observe it. Self-reported,
    // toggled via PATCH .../checklist/offsite-backup-confirmed below.
    offSiteBackup: checklist.offsiteBackupConfirmed
      ? { ok: true, detail: 'Confirmed by owner' }
      : { ok: false, detail: 'Not yet confirmed — see: sellright backup --offsite' },
  };
}

adminSystem.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/system/checklist', summary: 'Setup checklist status (plan §1.5)',
    responses: { 200: { description: 'OK', content: J(z.record(z.string(), z.object({ ok: z.boolean(), detail: z.string() }))) }, 401: { description: 'Unauthorized', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    const readiness = await computeReadiness(st.storeId, admin.isInstallationAdmin ? admin.id : null);
    return c.json(readiness, 200);
  }),
);

adminSystem.openapi(
  createRoute({
    method: 'patch', path: '/v1/admin/system/checklist/offsite-backup-confirmed', summary: 'Self-report that off-site backup is configured (host-side, not API-observable)',
    request: { body: { content: J(z.object({ confirmed: z.boolean() })) } },
    responses: { 200: { description: 'OK', content: J(z.object({ ok: z.boolean() })) }, 401: { description: 'Unauthorized', ...errBody }, 403: { description: 'Forbidden — write access required', ...errBody } },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    const st = requireStore(admin, c);
    requireWrite(st);
    const { confirmed } = c.req.valid('json');
    await mutateStoreConfig(st.storeId, (config) => ({
      ...config,
      checklist: { ...(config.checklist as Record<string, unknown> | undefined), offsiteBackupConfirmed: confirmed },
    }), { actor: admin.email, action: 'checklist-offsite-backup-confirmed' });
    return c.json({ ok: true }, 200);
  }),
);

// Best-effort audit — recovery-kit access and step-up verification are
// install-wide facts, not really "about" any one store, but audit_log is
// FORCE-RLS'd and store_id is NOT NULL. Scoped to whatever store the admin
// currently has selected (defaulting to their first, like every other admin
// route); an admin with zero store enrollments (shouldn't happen for a real
// installation admin — claiming always grants one) just skips the audit row
// rather than failing the underlying action.
async function auditSystemAction(admin: { email: string; stores: { storeId: string }[] }, action: string): Promise<void> {
  const storeId = admin.stores[0]?.storeId;
  if (!storeId) return;
  await withStore(storeId, (tx) => tx.insert(s.auditLog).values({ storeId, actor: admin.email, entity: 'installation', action }));
}

adminSystem.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/step-up', summary: 'Re-verify password (+ TOTP if enabled); unlocks step-up-gated actions for 5 minutes',
    request: { body: { content: J(z.object({ password: z.string().min(1).max(1024), totp: z.string().max(64).optional() })) } },
    responses: {
      200: { description: 'OK', content: J(z.object({ ok: z.boolean() })) },
      401: { description: 'Invalid password or 2FA code', ...errBody },
      409: { description: 'Credentials changed meanwhile (CREDENTIAL_CHANGED)', ...errBody },
      429: { description: 'Too many attempts', ...errBody },
    },
  }),
  async (c) => guard(c, async () => {
    const { admin, token } = await requireAdmin(c);
    requireHuman(admin); // agents never step up (deny set already blocks the route; belt and braces)
    const ip = clientIp(c);
    // Same gate as /v1/admin/login (rate-limit.ts, P1a) and the same per-account
    // budget — step-up IS a second password check.
    const retry = await reserveAdminAuthAttempt(ip, admin.email);
    if (retry > 0) {
      c.header('Retry-After', String(retry));
      throw new HttpError(429, `too many attempts — try again in ${retry}s`, 'RATE_LIMITED');
    }

    const { password, totp } = c.req.valid('json');
    const creds = await getAdminCredentialsById(admin.id);
    if (!(await verifyAdminPassword(c, password, creds?.passwordHash)) || !creds) {
      
      throw new HttpError(401, 'invalid password or 2FA code');
    }
    let receipt: { id: string; usedAt: Date } | undefined;
    // Issue #333: a passkey-only account (no authenticator app) steps up with its passkey (POST /v1/admin/step-up/passkey/*)
    // or here with a recovery code — never with the password alone.
    if (creds.totpSecret || (await adminPasskeyCount(admin.id)) > 0) {
      const factor = await verifyLoginFactor(admin.id, creds.totpSecret, totp);
      if (!factor.ok) throw new HttpError(401, 'invalid password or 2FA code');
      receipt = factor.receipt;
    }
    await clearAdminAuthFailures(ip, admin.email);

    // 0108 (design §5): owner-first commit of the proof — the captured snapshot (epoch, hash, stored TOTP version,
    // recovery receipt) must still be the owner row's, and the step-up is stamped with that epoch.
    if (!(await markStepUpVerifiedIfCurrent(admin.id, token, { epoch: creds.securityEpoch, passwordHash: creds.passwordHash, totpVersion: creds.totpVersion, receipt }))) {
      throw new HttpError(409, 'your credentials or session changed meanwhile — sign in again', 'CREDENTIAL_CHANGED');
    }
    await auditSystemAction(admin, 'step_up_verify');
    return c.json({ ok: true }, 200);
  }),
);

const RecoveryKitResponse = z.object({
  kitId: z.string().nullable(),
  generatedAt: z.string(),
  masterKeyPresent: z.boolean(),
  masterKey: z.string().nullable(),
  note: z.string(),
});

adminSystem.openapi(
  createRoute({
    method: 'get', path: '/v1/admin/system/recovery-kit', summary: 'Download the recovery kit (installation administrators only; requires a recent step-up)',
    responses: {
      200: { description: 'OK', content: J(RecoveryKitResponse) },
      401: { description: 'Unauthorized', ...errBody },
      403: { description: 'Forbidden — installation administrator required, or step-up needed', ...errBody },
    },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    requireInstallationAdmin(admin);
    requireStepUpEpoch(admin); // 0108: the step-up must be earned under the current security epoch
    const masterKey = env.SELLRIGHT_MASTER_KEY?.trim();
    if (!masterKey) throw new HttpError(503, 'SELLRIGHT_MASTER_KEY is not configured on this server');

    await markRecoveryKitDownloaded(admin.id);
    await auditSystemAction(admin, 'recovery_kit_download');

    return c.json({
      kitId: getEnvSource().RECOVERY_KIT_ID ?? null,
      generatedAt: new Date().toISOString(),
      masterKeyPresent: true,
      masterKey,
      note: 'Store this offline, away from this server. It is required to restore this install and is never re-derivable. Off-site backups are encrypted with a key derived from it.',
    }, 200);
  }),
);


// Health canary (PLAN 7.16, I-8). Installation administrators only. Enqueues
// one row per channel (and per email kind) through the real outbox paths,
// addressed only to store.config.health.canary.*. One emit per channel per
// minute per store.
const CanaryBody = z.object({
  slot: z.number().int().min(0),
  channels: z.array(z.enum(CANARY_CHANNELS)).min(1).max(CANARY_CHANNELS.length),
  kinds: z.array(z.enum(CANARY_EMAIL_KINDS)).min(1).max(CANARY_EMAIL_KINDS.length).optional(),
});

adminSystem.openapi(
  createRoute({
    method: 'post', path: '/v1/admin/system/canary', summary: 'Emit delivery canaries through the real outbox paths (installation administrators only; 1 per channel per minute per store)',
    request: { body: { content: J(CanaryBody) } },
    responses: {
      200: { description: 'Enqueued', content: J(z.object({
        slot: z.number().int(),
        rows: z.array(z.object({ channel: z.enum(CANARY_CHANNELS), kind: z.enum(CANARY_EMAIL_KINDS).optional(), id: z.string() })),
        skipped: z.array(z.object({ channel: z.enum(CANARY_CHANNELS), reason: z.string() })),
      })) },
      401: { description: 'Unauthorized', ...errBody },
      403: { description: 'Forbidden — installation administrator required', ...errBody },
      422: { description: 'Canary recipient not configured or refused', ...errBody },
      429: { description: 'Rate limited (1 per channel per minute)', ...errBody },
    },
  }),
  async (c) => guard(c, async () => {
    const { admin } = await requireAdmin(c);
    requireInstallationAdmin(admin);
    const st = requireStore(admin, c);
    const body = c.req.valid('json');
    const budget = await reserveCanaryEmit(st.storeId, body.channels);
    let result: Awaited<ReturnType<typeof emitHealthCanary>>;
    try {
      if (budget.retryAfter > 0) {
        throw new HttpError(429, 'canary rate limit: one emit per channel per minute', 'canary_rate_limited', undefined, { retryAfterSeconds: budget.retryAfter });
      }
      result = await emitHealthCanary(st.storeId, body);
    } catch (error) {
      await budget.release();
      throw error;
    }
    await auditSystemAction(admin, 'health_canary_emit');
    return c.json(result, 200);
  }),
);
