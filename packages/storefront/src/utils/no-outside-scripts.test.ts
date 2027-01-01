// VITE_NO_OUTSIDE_SCRIPTS: the policy with the setting on and off, and what stops asking outside hosts.
import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { loadCollectJs } from '~/services/NmiCollect';
import { dnsPrefetchOrigins } from '~/platform/dns-prefetch';
import { outsideScriptConflicts } from '~/platform/build-guards';
import { GOOGLE_RETURN_SCRIPT, pagePreloads, warmScript } from '~/platform/warm-graph.server';
import { buildCsp, withScriptHashes } from './csp';
import { noOutsideScripts } from './no-outside-scripts';
import { loadStripe } from './no-stripe';
import { clearSocialSignInCache, socialSignInIdsForHost } from './social-sign-in.server';
import { ipCountryFallbackEnabled } from './visitor-country';

const RULES = "'sha256-MnazFGrTDvWjs8L+6BgP0Xl4pYOqeN6SJdkY/YDPjJE=' 'sha256-8OUd2R1JlBz5uEAHMkMTKzN66yLw2ozWzOGPVsUH1CE=' 'sha256-ApBMEydHPRPbuZnDG2EHso4B/a6mja0Z5DXjRf7ugEQ='";
/** Every option a configured shop can hand over: none of them may widen the policy of a site with no outside script. */
const everything = {
	nonce: 'n',
	apiOrigin: 'https://api.example.test',
	turnstileSiteKey: 'k',
	sheerIdEnabled: true,
	youtubeEmbed: true,
	google: { script: ['https://accounts.google.com/gsi/client'], connect: ['https://accounts.google.com/gsi/'], frame: [], style: [] },
	apple: { script: ['https://appleid.cdn-apple.com/'], connect: [], frame: [], style: [] },
	analytics: { script: ['https://*.googletagmanager.com'], connect: [] },
};
const STRICT = [
	"default-src 'self'",
	`script-src 'self' ${RULES} 'nonce-n' 'wasm-unsafe-eval'`,
	"style-src 'self' 'unsafe-inline'",
	"img-src 'self' data:",
	"font-src 'self'",
	"connect-src 'self' https://*.workers.dev",
	"frame-src 'none'",
	"object-src 'none'",
	"base-uri 'none'",
	"worker-src 'self'",
	"form-action 'self'",
	"frame-ancestors 'none'",
	'upgrade-insecure-requests',
].join('; ');

afterEach(() => {
	vi.unstubAllEnvs();
	vi.unstubAllGlobals();
});

describe('the policy', () => {
	it('with the setting is the fixed one, whatever else is configured, and takes the shell hashes', () => {
		expect(buildCsp({ ...everything, noOutsideScripts: true })).toBe(STRICT);
		const shell = withScriptHashes(buildCsp({ nonce: undefined, noOutsideScripts: true }), ["'sha256-PAGE'"]);
		expect(shell).toContain(`script-src 'self' 'sha256-PAGE' ${RULES} 'wasm-unsafe-eval';`);
		expect(shell).not.toContain('cloudflareinsights');
	});

	it('without it is byte for byte what it was', () => {
		const before = `default-src 'self'; script-src 'self' ${RULES} 'nonce-n' https://js.stripe.com https://sandbox.nmi.com https://secure.nmi.com https://applepay.cdn-apple.com; style-src 'self' 'unsafe-inline' https://sandbox.nmi.com https://secure.nmi.com; img-src 'self' data: https:; font-src 'self' https://applepay.cdn-apple.com; connect-src 'self' https://api.stripe.com https://sandbox.nmi.com https://secure.nmi.com https://ipapi.co; frame-src https://js.stripe.com https://hooks.stripe.com https://sandbox.nmi.com https://secure.nmi.com; object-src 'none'; base-uri 'self'; worker-src 'self'; form-action 'self'; frame-ancestors 'none'; upgrade-insecure-requests`;
		for (const off of [undefined, false]) expect(buildCsp({ nonce: 'n', noOutsideScripts: off })).toBe(before);
		for (const raw of [undefined, '', '0', 'true']) expect(noOutsideScripts(raw)).toBe(false);
		expect(noOutsideScripts('1')).toBe(true);
	});

	it('is what Express sends, with X-Frame-Options DENY', () => {
		const entry = readFileSync(join(process.cwd(), 'src/entry.express.tsx'), 'utf8');
		expect(entry).toContain("res.setHeader('X-Frame-Options', noOutsideScripts() ? 'DENY' : 'SAMEORIGIN')");
		expect(entry).toContain('noOutsideScripts: noOutsideScripts(),');
	});
});

describe('with the setting nothing asks an outside host', () => {
	it('no payment script, no country lookup, no resource hint', async () => {
		vi.stubEnv('VITE_NO_OUTSIDE_SCRIPTS', '1');
		await expect(loadCollectJs('key', 'test')).rejects.toThrow('no outside script');
		expect(document.querySelectorAll('script')).toHaveLength(0);
		await expect(loadStripe()).resolves.toBeNull();
		expect(ipCountryFallbackEnabled(undefined)).toBe(false);
		expect(dnsPrefetchOrigins({ gateways: ['nmi', 'sezzle'], sheerIdEnabled: true, ipCountryFallback: undefined })).toEqual([]);
		expect(warmScript({ login: [], cart: [], home: [], shop: [], product: [], checkout: [] })).not.toMatch(/https?:\/\//);
	});

	it('the warm script preloads Stripe.js without the setting', () => {
		expect(warmScript({ login: [], cart: [], home: [], shop: [], product: [], checkout: [] })).toContain('js.stripe.com');
	});

	it('Apple is off and Google keeps its id', async () => {
		const fetcher = async () => ({ auth: { googleClientId: 'g', appleServicesId: 'a' } });
		clearSocialSignInCache();
		expect(await socialSignInIdsForHost('shop.example', { fetcher })).toEqual({ google: 'g', apple: 'a' });
		vi.stubEnv('VITE_NO_OUTSIDE_SCRIPTS', '1');
		expect(await socialSignInIdsForHost('shop.example', { fetcher })).toEqual({ google: 'g', apple: '' });
		clearSocialSignInCache();
	});

	it('refuses to build with a feature that is another host’s script', () => {
		expect(outsideScriptConflicts({ VITE_NO_OUTSIDE_SCRIPTS: '1', VITE_TURNSTILE_SITE_KEY: 'k', VITE_SHEERID_ENABLED: '1' })).toEqual(['VITE_TURNSTILE_SITE_KEY', 'VITE_SHEERID_ENABLED']);
		expect(outsideScriptConflicts({ VITE_NO_OUTSIDE_SCRIPTS: '1' })).toEqual([]);
		expect(outsideScriptConflicts({ VITE_TURNSTILE_SITE_KEY: 'k' })).toEqual([]);
	});
});

describe('sign-in addresses', () => {
	it('/login and /sign-in/google/ are sign-in pages like /sign-in', () => {
		for (const path of ['/sign-in', '/sign-in/', '/login', '/login/', '/sign-in/google/']) expect(pagePreloads(path, ['/build/a.js']), path).toEqual(['/build/a.js']);
		for (const path of ['/logins', '/sign-in/confirm/']) expect(pagePreloads(path, ['/build/a.js']), path).toEqual([]);
	});

	it('the head script takes the fragment out of the address before anything else', () => {
		const replaced: string[] = [];
		const win: Record<string, unknown> = {};
		new Function('window', 'location', 'history', GOOGLE_RETURN_SCRIPT)(win, { hash: '#id_token=t', pathname: '/sign-in/google/', search: '' }, { state: null, replaceState: (_: unknown, __: string, url: string) => replaced.push(url) });
		expect(win.__srGoogleReturn).toBe('#id_token=t');
		expect(replaced).toEqual(['/sign-in/google/']);
	});
});
