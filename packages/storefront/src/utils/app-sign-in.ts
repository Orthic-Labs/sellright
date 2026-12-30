/**
 * Signing a store's own app in with the person's store account (/sign-in/app/). The app opens the page in the browser with
 * `?redirect_uri=&code_challenge=&state=`; after the person's own press the store's account service (VITE_APP_SIGN_IN_PATH, on the
 * site's host) is told so with the session cookie, and names the address that leads back to the app. Nothing here logs or keeps
 * the query: it is read from the address bar when needed.
 */
import { noOutsideScripts } from './no-outside-scripts';

/** The service's path on this host, or null: the pages then do not exist. Only for a build without outside scripts, so nothing on the page can press for the person. */
export function appSignInPath(raw: unknown = import.meta.env.VITE_APP_SIGN_IN_PATH, strict = noOutsideScripts()): string | null {
	return strict && typeof raw === 'string' && /^\/api\/[a-z0-9-]+(?:\/[a-z0-9-]+)+$/.test(raw) ? raw : null;
}

/**
 * Where an app may be sent back to: a port of the person's own computer, or the site's own page that only its phone app can claim.
 * The service decides; this keeps the question itself from being shown for a link that leads anywhere else.
 */
export function appMayReturnTo(redirect: string, host: string): boolean {
	const port = /^http:\/\/127\.0\.0\.1:([1-9]\d{3,4})\/signed-in$/.exec(redirect)?.[1];
	return port ? Number(port) >= 1024 && Number(port) <= 65535 : redirect === `https://${host}/signed-in/app`;
}

export interface AppSignInAsk {
	redirect_uri: string;
	code_challenge: string;
	state: string;
}

/** What the app asked for, unchanged. A value that is missing, empty or there twice, or a way back to nowhere of ours: null. */
export function readAppSignInAsk(search: string, host: string): AppSignInAsk | null {
	const q = new URLSearchParams(search);
	const one = (name: string) => {
		const all = q.getAll(name);
		return all.length === 1 && all[0] ? all[0] : null;
	};
	const redirect_uri = one('redirect_uri'), code_challenge = one('code_challenge'), state = one('state');
	return redirect_uri && code_challenge && state && appMayReturnTo(redirect_uri, host) ? { redirect_uri, code_challenge, state } : null;
}

/**
 * The sign-in page's address when nobody is signed in and the app's page is asked for, else null. The server then answers with the
 * sign-in itself: a phone far away pays for every address it is sent on to. The browser takes the address over (SIGN_IN_ADDRESS_SCRIPT).
 */
export function signInInstead(method: string | undefined, url: string, host: string, cookie: string | undefined, path = appSignInPath()): string | null {
	const at = appPageQuery(method, url, path);
	if (at < 0 || !readAppSignInAsk(url.slice(at), host) || hasSessionCookie(cookie)) return null;
	return `/sign-in/?${isNewPerson(url, at) ? 'view=signup&' : ''}next=${encodeURIComponent(`/sign-in/app/${url.slice(at)}`)}`;
}

/**
 * The same page without a word about who asked, for a cache in front of the site: `/sign-in/`, or the form for a new account. The browser
 * has the query and puts the way back in itself (SIGN_IN_ADDRESS_SCRIPT); a way back that leads elsewhere is refused after the sign-in.
 */
export function sharedSignIn(method: string | undefined, url: string, cookie: string | undefined, path = appSignInPath()): string | null {
	const at = appPageQuery(method, url, path);
	// Not for `new=1` or a query without the app's question: a cache that leaves the query out would mix them up.
	const q = new URLSearchParams(at < 0 ? '' : url.slice(at));
	return at < 0 || hasSessionCookie(cookie) || q.has('new') || !q.get('redirect_uri') || !q.get('code_challenge') || !q.get('state') ? null : `/sign-in/${/^\/sign-in\/app\/new/.test(url) ? '?view=signup' : ''}`;
}

/** `/sign-in/app/new` for somebody who is signed in is the app's page like any other. */
export const appPageForCustomer = (method: string | undefined, url: string, cookie: string | undefined, path = appSignInPath()): string | null => {
	const at = appPageQuery(method, url, path);
	return at >= 0 && hasSessionCookie(cookie) && /^\/sign-in\/app\/new/.test(url) ? `/sign-in/app/${url.slice(at)}` : null;
};

const hasSessionCookie = (cookie: string | undefined): boolean => /(?:^|; ?)(?:__Host-)?sr_cust=[^;]/.test(cookie ?? '');
const appPageQuery = (method: string | undefined, url: string, path: string | null): number => {
	const at = url.indexOf('?');
	return path && method === 'GET' && at > 0 && /^\/sign-in\/app(\/new)?\/?$/.test(url.slice(0, at)) ? at : -1;
};
/** The app's "Get started": the form for a new account comes first. Nothing else depends on it. */
const isNewPerson = (url: string, at: number): boolean => /\/new\/?$/.test(url.slice(0, at)) || new URLSearchParams(url.slice(at)).get('new') === '1';
/** First in the head of the sign-in page: answered at the app page's address, it becomes the address it is. `sr-from-app` on <html>: a brand leaves out what leads out of the app's sheet. */
export const SIGN_IN_ADDRESS_SCRIPT = "/^\\/sign-in\\/app/.test(location.pathname)&&(function(r){/^http:\\/\\/127\\.0\\.0\\.1:[1-9]\\d{3,4}\\/signed-in$/.test(r)||r===location.origin+'/signed-in/app'||location.replace('/sign-in/app/?refused=1')})(new URLSearchParams(location.search).get('redirect_uri')||'');/^(\\/sign-in\\/app|\\?(view=signup&)?next=(%2F|\\/)sign-in(%2F|\\/)app)/.test(location.pathname.indexOf('/sign-in/app')?location.search:location.pathname)&&document.documentElement.classList.add('sr-from-app');/^\\/sign-in\\/app(\\/new)?\\/?$/.test(location.pathname)&&history.replaceState(history.state,'','/sign-in/?'+(/new\\/?$/.test(location.pathname)||new URLSearchParams(location.search).get('new')==='1'?'view=signup&':'')+'next='+encodeURIComponent('/sign-in/app/'+location.search))";

export type AppSignInResult = { kind: 'go'; to: string } | { kind: 'bad-link' | 'signed-out' | 'unverified' | 'later' };

/** VITE_APP_SIGN_IN_SETUP: the page where a customer first makes what the app opens (`/start/`), or null. */
export const appSetUpPath = (raw: unknown = import.meta.env.VITE_APP_SIGN_IN_SETUP): string | null => (typeof raw === 'string' && /^\/[a-z0-9-]+\/$/.test(raw) ? raw : null);

const MARK = 'sr-app-sign-in';
/**
 * The app's address kept through the set-up, in this tab only, for an hour. `ready` is the set-up's word that it is done: the app's page then
 * goes on without asking, once, within two minutes. Never by anything in an address, which anybody can write.
 */
export function keepAppSignIn(search: string): void {
	sessionStorage.setItem(MARK, JSON.stringify({ search, at: Date.now() }));
}
/** The question the app may still be waiting on, in this tab: for the page a browser lands on when it did not hand the address over. */
export const askedByApp = (): string | null => {
	const search = readMark()?.search;
	return search && readAppSignInAsk(search, window.location.host) ? search : null;
};
export function takeReadyAppSignIn(search: string): boolean {
	const kept = readMark();
	if (!kept || kept.search !== search || !kept.ready) return false;
	sessionStorage.removeItem(MARK);
	return Date.now() - kept.ready < 120_000;
}
function readMark(): { search: string; at: number; ready?: number } | null {
	try {
		const kept = JSON.parse(sessionStorage.getItem(MARK) ?? 'null') as { search: string; at: number; ready?: number } | null;
		return kept && Date.now() - kept.at < 3_600_000 ? kept : null;
	} catch {
		return null;
	}
}

/** Does this customer still have to make what the app opens? Only a plain yes counts: when in doubt the app itself says it. */
export async function needsSetUp(path: string, send: typeof fetch = fetch): Promise<boolean> {
	if (!appSetUpPath()) return false;
	try {
		const res = await send(path.replace(/\/[^/]+$/, ''), { method: 'POST', headers: { 'content-type': 'application/json' }, body: '{}', credentials: 'same-origin', cache: 'no-store', redirect: 'error', signal: AbortSignal.timeout(8_000) });
		return res.status === 200 && !((await res.json()) as { sync_worker_url?: unknown }).sync_worker_url;
	} catch {
		return false;
	}
}

/** Signed in a moment ago in this very page, on the way to the app: no question, on to the app. False: its page has something to say. */
export async function goOnToApp(to: string, replace: (url: string) => void = (url) => window.location.replace(url)): Promise<boolean> {
	const path = appSignInPath();
	const search = to.slice(to.indexOf('?'));
	const ask = path && readAppSignInAsk(search, window.location.host);
	if (!path || !ask) return false;
	if (await needsSetUp(path)) {
		// Straight on to making it; the set-up leads back to the app.
		keepAppSignIn(search);
		replace(appSetUpPath()!);
		return true;
	}
	const result = await askAppSignIn(path, ask);
	if (result.kind === 'go') {
		keepAppSignIn(search);
		replace(result.to);
	}
	return result.kind === 'go';
}

export async function askAppSignIn(path: string, ask: AppSignInAsk, send: typeof fetch = fetch): Promise<AppSignInResult> {
	try {
		const res = await send(path, {
			method: 'POST',
			headers: { 'content-type': 'application/json' },
			body: JSON.stringify(ask),
			credentials: 'same-origin',
			cache: 'no-store',
			redirect: 'error',
			referrerPolicy: 'no-referrer',
			signal: AbortSignal.timeout(15_000),
		});
		if (res.status === 400) return { kind: 'bad-link' };
		if (res.status === 401) return { kind: 'signed-out' };
		if (res.status === 403) return { kind: (await res.text()).includes('"email_unverified"') ? 'unverified' : 'later' };
		const to = res.status === 200 ? ((await res.json()) as { return_to?: unknown } | null)?.return_to : null;
		return typeof to === 'string' && to ? { kind: 'go', to } : { kind: 'later' };
	} catch {
		return { kind: 'later' };
	}
}
