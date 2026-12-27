/**
 * The confirmation page's address carries the order's receipt token (`?rt=`): whoever has it can read the order. The measurement tag
 * sends the page's address to third parties, so the token is taken out of the address before the tag can see it and kept for this tab.
 */
const KEY = 'sr-receipt:';
const PATH = /^\/checkout\/confirmation\/([^/?#]+)/;

/** Inline, in the head of a confirmation page, before the tag's loader: the token goes from the address into this tab's storage. */
export const RECEIPT_LINK_SOURCE =
	"(function(w,l,m,u,t){try{m=/^\\/checkout\\/confirmation\\/([^/]+)/.exec(l.pathname);u=new URL(l.href);t=u.searchParams.get('rt');if(!m||!t)return;w.sessionStorage.setItem('sr-receipt:'+decodeURIComponent(m[1]),t);u.searchParams.delete('rt');w.history.replaceState(w.history.state,'',u.pathname+u.search+u.hash);}catch(e){}})(window,location);";

/** The address to go to within the site: the same without the token, or unchanged when this browser cannot keep the token. */
export function keepReceipt(path: string): string {
	const code = PATH.exec(path)?.[1];
	const url = new URL(path, 'http://x');
	const token = url.searchParams.get('rt');
	if (!code || !token) return path;
	try {
		sessionStorage.setItem(KEY + decodeURIComponent(code), token);
	} catch {
		return path;
	}
	url.searchParams.delete('rt');
	return url.pathname + url.search + url.hash;
}

/** The token of an order's confirmation page: from the address, else from this tab. */
export function receiptOf(code: string, params: URLSearchParams): string | undefined {
	const sent = params.get('rt');
	if (sent) return sent;
	try {
		return sessionStorage.getItem(KEY + code) || undefined;
	} catch {
		return undefined;
	}
}

/** Pages whose own address may hold a token or an email address: the measurement tag never loads there. */
const PRIVATE_PAGES = /^\/(private|password-reset|forgot-password|sign-in\/confirm|verify|verify-email-address-change|track-order|orders|account\/magic-link|subscriber|newsletter)(\/|$)/;
export const holdsSecret = (pathname: string): boolean => PRIVATE_PAGES.test(pathname);
export const isConfirmation = (pathname: string): boolean => PATH.test(pathname);
