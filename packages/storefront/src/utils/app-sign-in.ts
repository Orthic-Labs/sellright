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

export interface AppSignInAsk {
	redirect_uri: string;
	code_challenge: string;
	state: string;
}

/** What the app asked for, unchanged. A value that is missing, empty or there twice: null. The service judges the values. */
export function readAppSignInAsk(search: string): AppSignInAsk | null {
	const q = new URLSearchParams(search);
	const one = (name: string) => {
		const all = q.getAll(name);
		return all.length === 1 && all[0] ? all[0] : null;
	};
	const redirect_uri = one('redirect_uri'), code_challenge = one('code_challenge'), state = one('state');
	return redirect_uri && code_challenge && state ? { redirect_uri, code_challenge, state } : null;
}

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
