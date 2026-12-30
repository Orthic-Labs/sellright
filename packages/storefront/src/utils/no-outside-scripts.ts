/**
 * VITE_NO_OUTSIDE_SCRIPTS=1: a build whose pages load and frame nothing from another host. The policy (utils/csp.ts) enforces it;
 * code that would ask an outside host reads this and does not ask. A build setting, so server and browser cannot disagree.
 */
export const noOutsideScripts = (raw: unknown = import.meta.env.VITE_NO_OUTSIDE_SCRIPTS): boolean => raw === '1';
