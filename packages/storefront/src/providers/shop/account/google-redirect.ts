/**
 * Google sign-in by redirect, for a build without outside script: our own button goes to Google's page, which comes back to
 * /sign-in/google/ with an ID token in the fragment. No client secret. The token is never logged or stored.
 */
import { safeNextPath } from '~/utils/sign-in-next';

export const GOOGLE_AUTHORIZE_URL = 'https://accounts.google.com/o/oauth2/v2/auth';
export const GOOGLE_RETURN_PATH = '/sign-in/google/';
export const GOOGLE_REDIRECT_KEY = 'sr_google_redirect';
/** Where the head script (platform/warm-graph.server.ts) keeps the fragment it takes out of the address bar. */
export const GOOGLE_FRAGMENT_GLOBAL = '__srGoogleReturn';

export const GOOGLE_FAILED = 'Google sign-in did not finish. Please sign in again.';
export const GOOGLE_CANCELLED = 'Google sign-in was cancelled.';

/** Where the visitor goes back to: `next` is a sign-in's `?next=`, `page` the page the login modal was opened on. */
export interface GoogleBack {
	next?: string | null;
	page?: string | null;
}

const random = (): string => btoa(String.fromCharCode(...crypto.getRandomValues(new Uint8Array(32)))).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');

export function startGoogleRedirect(clientId: string, back: GoogleBack, go: (url: string) => void = (url) => window.location.assign(url)): void {
	const state = random();
	const nonce = random();
	sessionStorage.setItem(GOOGLE_REDIRECT_KEY, JSON.stringify({ state, nonce, ...back }));
	const query = new URLSearchParams({
		response_type: 'id_token',
		response_mode: 'fragment',
		scope: 'openid email profile',
		prompt: 'select_account',
		client_id: clientId,
		redirect_uri: `${window.location.origin}${GOOGLE_RETURN_PATH}`,
		state,
		nonce,
	});
	go(`${GOOGLE_AUTHORIZE_URL}?${query}`);
}

/** Compares every character whatever the first difference is. */
function sameText(a: string, b: string): boolean {
	let diff = a.length ^ b.length;
	for (let i = 0; i < a.length; i++) diff |= a.charCodeAt(i) ^ b.charCodeAt(i % (b.length || 1));
	return diff === 0;
}

export type GoogleReturn = ({ ok: true; credential: string; nonce: string } | { ok: false; message: string }) & GoogleBack;

/** Reads Google's answer, once: the fragment leaves the address bar first, and the stored values are used up. */
export function takeGoogleReturn(): GoogleReturn {
	const held = window as unknown as Record<string, string | undefined>;
	const hash = held[GOOGLE_FRAGMENT_GLOBAL] || window.location.hash;
	delete held[GOOGLE_FRAGMENT_GLOBAL];
	if (window.location.hash) window.history.replaceState(window.history.state, '', window.location.pathname + window.location.search);
	let kept: { state?: unknown; nonce?: unknown; next?: string; page?: string } = {};
	try {
		kept = JSON.parse(sessionStorage.getItem(GOOGLE_REDIRECT_KEY) ?? '{}') ?? {};
		sessionStorage.removeItem(GOOGLE_REDIRECT_KEY);
	} catch {
		// unreadable or blocked storage: nothing was started here
	}
	const back = { next: safeNextPath(kept.next), page: safeNextPath(kept.page) };
	const answer = new URLSearchParams(hash.replace(/^#/, ''));
	const state = answer.get('state') ?? '';
	if (typeof kept.state !== 'string' || typeof kept.nonce !== 'string' || !sameText(state, kept.state)) return { ok: false, message: GOOGLE_FAILED, ...back };
	const credential = answer.get('id_token');
	if (!credential) return { ok: false, message: answer.get('error') === 'access_denied' ? GOOGLE_CANCELLED : GOOGLE_FAILED, ...back };
	return { ok: true, credential, nonce: kept.nonce, ...back };
}
