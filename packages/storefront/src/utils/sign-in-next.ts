import { goOnToApp } from './app-sign-in';

/** Same-site path a sign-in may return to (`?next=`): a single-slash absolute path only — never a scheme, `//host` or backslash form. */
export function safeNextPath(raw: string | null | undefined): string | null {
	if (!raw || raw.length > 2048 || !raw.startsWith('/') || raw.startsWith('//') || [...raw].some((ch) => ch === '\\' || ch.charCodeAt(0) < 32)) return null;
	return raw;
}

/** Where a successful sign-in goes: the validated `?next=` of the current URL, else the account home. Browser-only. */
export function signInDestination(search: string = typeof window === 'undefined' ? '' : window.location.search): string {
	return safeNextPath(new URLSearchParams(search).get('next')) ?? '/account';
}

/** Sign-in link that returns to `path` (a same-site path with optional query) afterwards. */
export const signInHref = (path: string): string => {
	const next = safeNextPath(path);
	return next ? `/sign-in?next=${encodeURIComponent(next)}` : '/sign-in';
};

/** A `?next=` naming a page of the shop itself; the account home is the default, so it does not count. */
export function signInReturnPath(search: string = typeof window === 'undefined' ? '' : window.location.search): string | null {
	const next = safeNextPath(new URLSearchParams(search).get('next'));
	return next && !/^\/account\/?$/.test(next) ? next : null;
}

/** The store's fixed address for after a sign-in (`auth.afterSignInUrl`): https without credentials, else null. */
export function safeAfterSignInUrl(raw: unknown): string | null {
	if (typeof raw !== 'string') return null;
	try {
		const url = new URL(raw);
		return url.protocol === 'https:' && !url.username && !url.password ? url.href : null;
	} catch {
		return null;
	}
}

/**
 * Leaves a successful sign-in. A `?next=` page of the shop wins; then the store's `auth.afterSignInUrl` (handed over by
 * the server, never taken from the request), with a full page load; then the account home. Browser-only.
 */
export async function goAfterSignIn(
	go: (path: string) => unknown,
	afterSignInUrl: string | null | undefined,
	leave: (url: string) => void = (url) => window.location.assign(url),
): Promise<void> {
	const url = signInReturnPath() ? null : safeAfterSignInUrl(afterSignInUrl);
	if (url) return leave(url);
	const to = signInDestination();
	// The app's page comes ready from the server and with its own headers: a new document, not a step inside this one.
	if (/^\/sign-in\/app(?:\/|\?|$)/.test(to)) return (await goOnToApp(to)) ? undefined : leave(to);
	await go(to);
}

/** What a store offers at sign-in, as the server read it for this host. */
export interface SignInMethods {
	google: string;
	apple: string;
	passkeys: boolean;
	magicLink: boolean;
	afterSignInUrl: string | null;
}
