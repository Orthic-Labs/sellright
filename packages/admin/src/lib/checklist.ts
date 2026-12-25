import type { Checklist, ChecklistItem, ChecklistKey } from '../api';
import { ApiError } from './api-error';

type Requirement = NonNullable<ChecklistItem['requirement']>;
export interface ChecklistLine extends ChecklistItem {
  key: ChecklistKey; label: string; requirement: Requirement; status: string; tone: 'positive' | 'info' | 'attention' | 'neutral';
  /** Where to act on it, named for what happens there. */
  action?: { to: string; label: string };
}

const SETTINGS: Array<{ key: ChecklistKey; label: string; action?: { to: string; label: string }; older: Requirement }> = [
  { key: 'payments', label: 'Payments', action: { to: '/settings/payments', label: 'Open payments' }, older: 'required' },
  { key: 'email', label: 'Email', action: { to: '/settings/email', label: 'Open email settings' }, older: 'required' },
  { key: 'recoveryKit', label: 'Recovery kit', older: 'required' },
  { key: 'products', label: 'Products', action: { to: '/products', label: 'Open products' }, older: 'recommended' },
  { key: 'shipping', label: 'Shipping', action: { to: '/settings/shipping', label: 'Open shipping methods' }, older: 'recommended' },
  { key: 'tax', label: 'Tax', action: { to: '/tax-zones', label: 'Open taxes' }, older: 'recommended' },
  { key: 'shippingAndTax', label: 'Shipping and tax', action: { to: '/settings/shipping', label: 'Open shipping methods' }, older: 'recommended' },
  { key: 'domain', label: 'Storefront address', action: { to: '/settings', label: 'Open store profile' }, older: 'manual' },
  { key: 'offSiteBackup', label: 'Off-site backup', older: 'manual' },
];

export const checklistLabel = (key: string): string => SETTINGS.find((x) => x.key === key)?.label ?? key;

export const GROUPS: Array<{ requirement: Requirement; title: string }> = [
  { requirement: 'required', title: 'Required to publish' },
  { requirement: 'recommended', title: 'Recommended' },
  { requirement: 'manual', title: 'For you to check' },
  { requirement: 'not_applicable', title: 'Not needed for this store' },
];

function status(x: ChecklistItem, requirement: Requirement): Pick<ChecklistLine, 'status' | 'tone'> {
  if (requirement === 'not_applicable') return { status: 'Not needed', tone: 'neutral' };
  if (x.state === 'unavailable') return { status: 'Can’t be checked', tone: 'attention' };
  if (x.state === 'verified') return { status: 'Verified', tone: 'positive' };
  if (!x.ok) return { status: 'To do', tone: requirement === 'required' ? 'attention' : 'neutral' };
  return { status: requirement === 'manual' ? 'Set, not checked' : 'Set up', tone: 'info' };
}

/** The server's lines in reading order. A server from before `requirement` still sends the same keys with ok and detail. */
export function checklistLines(data: Checklist): ChecklistLine[] {
  return SETTINGS.flatMap(({ key, label, action, older }) => {
    const x = data[key];
    // The pair is for older admin pages; a server that tells shipping and tax apart sends them on their own.
    if (!x || (key === 'shippingAndTax' && data.shipping)) return [];
    const requirement = x.requirement ?? older;
    return [{ ...x, key, label, action, requirement, ...status(x, requirement) }];
  });
}

/** The checks a refused publish named, or null when it was refused for another reason. */
export function failingChecks(e: unknown): string[] | null {
  if (!(e instanceof ApiError) || e.code !== 'READINESS_NOT_MET') return null;
  const failing = e.body?.failing;
  return Array.isArray(failing) ? failing.filter((k): k is string => typeof k === 'string') : [];
}
