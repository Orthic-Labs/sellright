/** Deployment rules both engines install by name (Go: internal/licensing/replay/rules.go), and the functions of the
 *  licensing engine that plugins call without a route of the engine's own. */
import { z } from '@hono/zod-openapi';
import * as act from '../src/licensing/activations.js';
import * as lease from '../src/licensing/device-leases.js';
import { clearDevicePolicies, registerDevicePolicy } from '../src/licensing/device-policy.js';
import { ALLOW, clearEntitlementPolicy, DENY_NOTFOUND, denyPlatform, registerEntitlementPolicy } from '../src/licensing/entitlement-policy.js';
import { clearEntitlementProvider, EntitlementVeto, registerEntitlementProvider } from '../src/licensing/entitlement-provider.js';
import { buildEntitlements, clearTierCatalogs, registerTierCatalog } from '../src/licensing/entitlements.js';
import { licensedLineEditViolations } from '../src/licensing/edit-reconcile.js';
import { signEntitlement } from '../src/licensing/sign.js';
import { ensureStoreKitLicense, issueStoreKitActivation, storeKitLicenseKey } from '../src/licensing/storekit-license.js';
import { _resetStoreKitPoliciesForTests, registerStoreKitPolicy } from '../src/licensing/storekit/policy.js';
import { sellrightRespond, sourceFromTransaction } from '../src/licensing/storekit/default-policy.js';
import { env } from '../src/env.js';
import { currentLockSet } from '../src/db/locks.js';
import { sql } from 'drizzle-orm';

/** A StoreKit policy that uses every hook: an upgrade needs a second purchase of the same buyer, a refund of that one ends
 *  the upgrade too, and the rows this touches are added to the lock plan. */
function paired() {
  const dependents = async (tx: any, storeId: string, licenses: string[]) => licenses.length === 0 ? [] : (await tx.execute(sql`SELECT id::text AS id, order_id::text AS "orderId" FROM license WHERE store_id = ${storeId} AND metadata->>'upgrade_of' IN (${sql.join(licenses.map((x) => sql`${x}`), sql`, `)}) ORDER BY id`)).rows as Array<{ id: string; orderId: string | null }>;
  registerStoreKitPolicy({
    id: 'paired', appKeys: ['acme'], linkRequestExtension: { pairedTransaction: z.string().optional(), hint: z.enum(['a', 'b']).optional() },
    async validateLink(i) {
      const x = i.request.extensions as { pairedTransaction?: string; hint?: string };
      if (x.hint === 'b') return { ok: false, status: 422, message: 'hint b is refused' };
      if (i.primary.productId !== 'pro.upgrade') return { ok: true, proofs: { primary: i.primary, paired: null }, facts: { hint: x.hint ?? null } };
      const second = await i.verifyPaired(x.pairedTransaction ?? '');
      if (second.kind !== 'ok' || second.payload.appAccountToken !== i.primary.appAccountToken) return { ok: false, status: 409, message: 'a matching purchase is required' };
      return { ok: true, proofs: { primary: i.primary, paired: second.payload }, facts: { hint: x.hint ?? null } };
    },
    decideMaterialize: (i) => i.action === 'expire' || i.productId === 'pro.upgrade' ? { materialize: false } : { materialize: true, entitlement: { ...i.appCfg.productMap[i.productId ?? ''], tier: 'materialized' } },
    async lockPlan(tx, subject) {
      if (subject.kind !== 'notification') return { purchases: [], licenseIds: [], orderIds: [] };
      const p = subject.purchase, own = (await tx.execute(sql`SELECT license_id::text AS id FROM storekit_purchase WHERE store_id = ${p.storeId} AND environment = ${p.environment} AND original_transaction_id = ${p.originalTransactionId} AND license_id IS NOT NULL`)).rows as Array<{ id: string }>;
      const d = await dependents(tx, p.storeId, own.map((r) => r.id)); return { purchases: [], licenseIds: d.map((r) => r.id), orderIds: d.flatMap((r) => r.orderId ? [r.orderId] : []) };
    },
    async issue(tx, held, i) {
      const base = { storeId: i.storeId, storekitAppId: i.appCfg.id, appKey: i.appCfg.appKey };
      if (i.purpose === 'materialize') { const l = await ensureStoreKitLicense(tx, { ...base, source: i.source, entitlement: i.entitlement }); return l.kind === 'ok' ? { kind: 'ok', license: l, entitlement: i.entitlement, credential: null, disclosed: {} } : { kind: 'account_conflict' }; }
      const source = sourceFromTransaction(i.proofs.primary), key = storeKitLicenseKey(base.appKey, source); let of: string | null = null;
      if (i.proofs.paired) {
        const old = await ensureStoreKitLicense(tx, { ...base, customerId: i.customerId, source: sourceFromTransaction(i.proofs.paired), entitlement: i.appCfg.productMap[i.proofs.paired.productId] ?? null }); if (old.kind !== 'ok') return { kind: 'account_conflict' };
        const [row] = (await tx.execute(sql`SELECT status::text AS status, metadata->>'upgraded_to' AS "to" FROM license WHERE id = ${old.id}`)).rows as Array<{ status: string; to: string | null }>;
        if (row!.status !== 'active') return { kind: 'rejected', code: 'mobile_source_required' }; if (row!.to && row!.to !== key) return { kind: 'rejected', code: 'credit_used' };
        await tx.execute(sql`UPDATE license SET metadata = metadata || ${JSON.stringify({ upgraded_to: key })}::jsonb WHERE id = ${old.id}`); of = old.id;
      }
      const l = await ensureStoreKitLicense(tx, { ...base, customerId: i.customerId, source, entitlement: i.entitlement }); if (l.kind !== 'ok') return { kind: 'account_conflict' };
      if (of) await tx.execute(sql`UPDATE license SET metadata = metadata || ${JSON.stringify({ upgrade_of: of, hint: i.facts.hint })}::jsonb WHERE id = ${l.id}`);
      const a = await issueStoreKitActivation(tx, { ...base, licenseKey: l.licenseKey, deviceIdHash: i.device.deviceIdHash, deviceLabel: i.device.label, platform: i.device.platform ?? undefined });
      if (a.kind === 'full') return { kind: 'rejected', code: 'seat_limit' }; if (a.kind !== 'ok') return { kind: 'rejected', code: 'notfound' };
      return { kind: 'ok', license: l, entitlement: i.entitlement, credential: { ...a, kind: 'activation' }, disclosed: { licenseKey: l.licenseKey, locks: new Set(currentLockSet(tx)!.plan.purchases.map((p) => p.environment + p.originalTransactionId)).size } };
    },
    async cascade(tx, held, c) {
      if (c.action === 'revoke' && c.licenseId) for (const d of await dependents(tx, c.purchase.storeId, [c.licenseId])) {
        if (!currentLockSet(tx)!.plan.licenseIds.includes(d.id)) throw new Error('a dependent is not locked');
        await tx.execute(sql`UPDATE license SET status = 'revoked', updated_at = now() WHERE id = ${d.id}`); await tx.execute(sql`UPDATE license_activation SET state = 'revoked', revoked_at = now(), generation = generation + 1 WHERE license_id = ${d.id} AND state = 'active'`);
      }
      return { restoreActivations: c.action !== 'restore' };
    },
    respond(o) {
      if (o.kind === 'issue_rejected' && o.result.kind === 'rejected' && (o.result.code === 'credit_used' || o.result.code === 'mobile_source_required')) return { status: 409, message: 'the other purchase cannot be used: ' + o.result.code };
      const r = sellrightRespond(o); return o.kind === 'issued' && r.status === 200 ? { status: 200, body: { ...r.body, ...o.result.disclosed } } : r;
    },
  });
}

export function install(name: string) {
  _resetStoreKitPoliciesForTests(); env.STOREKIT_ALLOW_SANDBOX = name === 'no sandbox' ? '0' : '1'; if (name === 'paired') paired();
  clearDevicePolicies(); clearEntitlementPolicy(); clearEntitlementProvider(); clearTierCatalogs();
  if (name === 'none' || name === 'paired' || name === 'no sandbox') return;
  registerTierCatalog('acme', { aliases: { family: 'pro' }, features: { pro: ['export', 'sync'] } });
  registerDevicePolicy('acme', { marker: 'pools-v1', poolCaps: { computer: 2, mobile: 1, living_room: 1 }, pooledSeats: true, leasablePools: ['computer', 'mobile', 'living_room'], platformPools: { tvos: 'living_room' }, leaseTtlSeconds: 3600, leaseGraceSeconds: 60,
    activationSources: { desktop: { deviceClass: 'desktop', pool: 'computer' }, phone: { deviceClass: 'iphone', pool: 'mobile' } } });
  if (name === 'pools') return;
  const m = (v: unknown) => (v ?? {}) as Record<string, unknown>;
  registerEntitlementPolicy({
    id: 'scripted',
    preRoute: (c) => c.header('x-client') === 'blocked' ? { status: 403, message: 'client is blocked' } : undefined,
    requestExtensions: { activate: z.object({ platform: z.enum(['mac', 'win']).optional() }), trial: z.object({ campaign: z.string().optional() }) },
    authorize: (c) => m(c.license.metadata).sandbox === true ? DENY_NOTFOUND : m(c.license.metadata).only && m(c.license.metadata).only !== (c.platform ?? c.ext.platform ?? c.pool) ? denyPlatform('only ' + m(c.license.metadata).only) : ALLOW,
    claims: (c) => m(c.license.metadata).scope ? { entitlementScope: m(c.license.metadata).scope as 'full' } : undefined,
    leaseUnlimited: (c) => m(c.license.metadata).unlimited === true,
    trial: (c) => c.outcome === 'resend' ? { days: Number(m(c.priorMetadata).days ?? 14) } : { days: c.ext.campaign ? 7 : 3.5, metadata: { days: c.ext.campaign ? 7 : 3.5, campaign: c.ext.campaign ?? null } },
  });
  const token = (c: any) => { const e = buildEntitlements({ appKey: c.appKey, metadata: c.license.metadata }); return e.tier ? signEntitlement({ licenseId: c.license.id, app: c.appKey, tier: e.tier, features: e.features, deviceId: c.deviceId ?? 'none', expiresAtUnix: c.license.expiresAt ? Math.floor(c.license.expiresAt.getTime() / 1000) : null, offeredVersions: c.offeredVersions }) : null; };
  registerEntitlementProvider({
    onActivate: async (tx, c) => { if (c.deviceId.startsWith('veto')) throw new EntitlementVeto(403, 'on_hold', 'this licence is on hold'); if (c.deviceId.startsWith('crash')) throw new Error('provider failed');
      return { message: 'Welcome', signedToken: token(c), recorded: await act.recordCanonicalEntitlementIssuance(tx, { activationId: c.activationId, appKey: c.appKey }), entitlements: buildEntitlements({ appKey: c.appKey, metadata: c.license.metadata }) }; },
    onRefresh: async (_tx, c) => { if (m(c.license.metadata).frozen) throw new EntitlementVeto(409, 'frozen', 'try later'); return { signedToken: token(c) }; },
    onDeactivate: async (_tx, c) => { if (c.activationToken === 'locked') throw new EntitlementVeto(409, 'locked', 'support hold'); return { released: true }; },
    onTrial: async (_tx, c) => { if (c.email.startsWith('veto')) throw new EntitlementVeto(403, 'no_trial', 'no trial for you'); return { outcome: c.outcome }; },
  });
}

export async function call(tx: any, storeId: string, fn: string, i: any): Promise<any> {
  switch (fn) {
    case 'lease': return lease.issueDeviceLease(tx, { storeId, ...i });
    case 'renew': return lease.renewDeviceLease(tx, { storeId, ...i });
    case 'revokeDevice': return lease.revokeDeviceRemote(tx, { storeId, ...i });
    case 'removeDevice': return lease.removeDeviceOffline(tx, { storeId, ...i });
    case 'activate': { const r = await act.activateLicenseOnDevice(tx, { storeId, ...i }); return r.kind === 'ok' ? { kind: 'ok', activationId: r.activationId, activationToken: r.activationToken } : r; }
    case 'recordToken': return { ok: await act.recordCanonicalEntitlementIssuance(tx, i) };
    case 'stranded': return { lines: (await licensedLineEditViolations(tx, storeId, i.orderId, i.lines)).sort() };
    default: throw new Error('no function ' + fn);
  }
}
