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
	const at = url.indexOf('?');
	if (!path || method !== 'GET' || at < 0 || !/^\/sign-in\/app\/?$/.test(url.slice(0, at)) || !readAppSignInAsk(url.slice(at), host)) return null;
	if (/(?:^|; ?)(?:__Host-)?sr_cust=[^;]/.test(cookie ?? '')) return null;
	return `/sign-in/?next=${encodeURIComponent(`/sign-in/app/${url.slice(at)}`)}`;
}
/** First in the head of the sign-in page: answered at the app page's address, it becomes the address it is. */
export const SIGN_IN_ADDRESS_SCRIPT = "/^\\/sign-in\\/app\\/?$/.test(location.pathname)&&history.replaceState(history.state,'','/sign-in/?next='+encodeURIComponent('/sign-in/app/'+location.search))";

export type AppSignInResult = { kind: 'go'; to: string } | { kind: 'bad-link' | 'signed-out' | 'unverified' | 'later' };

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
