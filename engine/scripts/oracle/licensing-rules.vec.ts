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

export function install(name: string) {
  clearDevicePolicies(); clearEntitlementPolicy(); clearEntitlementProvider(); clearTierCatalogs();
  if (name === 'none') return;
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
