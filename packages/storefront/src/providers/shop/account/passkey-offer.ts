// Whether to offer a passkey to somebody who has just signed in another way. Browser-only.
import { listPasskeys } from './passkeys';
import { signInReturnPath } from '~/utils/sign-in-next';

export const OFFER_DISMISSED_KEY = 'sr_passkey_offer_dismissed';
/** Nobody waits longer than this for the question. */
export const OFFER_WAIT_MS = 400;

/** Whether this device can hold a passkey of its own. Asked beside the sign-in request, so that it costs no time. */
export const platformAuthenticator = (): Promise<boolean> =>
	Promise.resolve()
		.then(() => window.PublicKeyCredential.isUserVerifyingPlatformAuthenticatorAvailable())
		.catch(() => false);

export function dismissPasskeyOffer(): void {
	try {
		localStorage.setItem(OFFER_DISMISSED_KEY, '1');
	} catch {
		// storage blocked: asked again next time
	}
}

function dismissed(): boolean {
	try {
		return localStorage.getItem(OFFER_DISMISSED_KEY) === '1';
	} catch {
		return false;
	}
}

/** Call once signed in: the account's passkeys can only be read then. Any doubt, and any delay, means no offer. */
export async function passkeyOfferDue(storeAllows: boolean | undefined, platform: Promise<boolean>): Promise<boolean> {
	if (!storeAllows || signInReturnPath() || dismissed()) return false;
	let timer: ReturnType<typeof setTimeout> | undefined;
	const late = new Promise<false>((resolve) => (timer = setTimeout(() => resolve(false), OFFER_WAIT_MS)));
	const due = (async () => {
		if (!(await platform)) return false;
		const list = await listPasskeys();
		return list.ok && list.items.length === 0;
	})().catch(() => false);
	try {
		return await Promise.race([due, late]);
	} finally {
		clearTimeout(timer);
	}
}
