import { $, component$, useSignal, useVisibleTask$ } from '@qwik.dev/core';
import { routeLoader$, type RequestHandler } from '@qwik.dev/router';
import { AUTH_TOKEN, HOST_AUTH_TOKEN } from '~/constants';
import { logout } from '~/providers/shop/account/account';
import { bootstrapCustomer } from '~/providers/shop/account/bootstrap.server';
import { useStoreIdentityLoader } from '~/routes/layout';
import { clearCustomerCacheAfterMutation, getMe } from '~/services/customer';
import { appSignInPath, askAppSignIn, readAppSignInAsk } from '~/utils/app-sign-in';
import { createSEOHead } from '~/utils/seo';
import { signInHref } from '~/utils/sign-in-next';
import { srErrorStatus } from '~/utils/sellright';
import { notFoundMarkup } from '../../[...catchall]/index';

export const head = createSEOHead({ title: 'Sign in to the app', description: 'Sign in to the app on this device.', noindex: true });

/** Who is signed in is asked here, before anything is sent: a page that first loads its code to find out keeps a phone waiting. */
export const onRequest: RequestHandler = async ({ headers, status, cookie, url, redirect, sharedMap, method }) => {
	headers.set('Referrer-Policy', 'no-referrer');
	if (!appSignInPath()) return void status(404);
	if (method !== 'GET' || url.pathname.endsWith('/q-data.json')) return;
	if (!readAppSignInAsk(url.search, url.host)) return;
	const toSignIn = () => redirect(302, signInHref(url.pathname + url.search).replace('/sign-in?', '/sign-in/?')); // its final address: no second redirect
	if (!cookie.get(HOST_AUTH_TOKEN)?.value && !cookie.get(AUTH_TOKEN)?.value) throw toSignIn();
	try {
		await bootstrapCustomer(headers, sharedMap);
	} catch (error) {
		if (srErrorStatus(error) === 401) throw toSignIn();
	}
};

/** The question as it can be asked at once. Null: the page finds out itself (the shop did not answer, or no new document). */
export const useAppSignInCustomer = routeLoader$(async ({ headers, sharedMap, url }): Promise<{ step: Step; email: string } | null> => {
	if (!appSignInPath()) return null;
	if (!readAppSignInAsk(url.search, url.host)) return { step: 'bad-link', email: '' };
	try {
		const me = await bootstrapCustomer(headers, sharedMap);
		return { step: me.emailVerified ? 'ask' : 'unverified', email: me.email };
	} catch {
		return null;
	}
});

type Step = 'loading' | 'ask' | 'sending' | 'cancelled' | 'bad-link' | 'unverified' | 'later';

const SAYS: Partial<Record<Step, string>> = {
	loading: 'One moment…',
	cancelled: 'Nothing was signed in. You can close this tab.',
	'bad-link': 'This link does not come from the app. Start again in the app.',
	unverified: 'Your email address is not confirmed yet. Open the link we sent you, then start again in the app.',
	later: 'That did not work. Try again in a moment.',
};

/** Anybody can send somebody a link to this page: nothing is signed in without the press, and no choice is remembered. */
export default component$(() => {
	const { identity } = useStoreIdentityLoader().value;
	const known = useAppSignInCustomer().value;
	const step = useSignal<Step>(known?.step ?? 'loading');
	const email = useSignal(known?.email ?? '');

	const toSignIn = $(() => window.location.replace(signInHref(window.location.pathname + window.location.search)));

	useVisibleTask$(async () => {
		if (!appSignInPath()) return;
		// Reached from the sign-in page without a new document, it would keep that page's headers.
		const loaded = performance.getEntriesByType('navigation')[0]?.name;
		if (loaded && new URL(loaded).pathname.replace(/\/$/, '') !== window.location.pathname.replace(/\/$/, '')) return window.location.reload();
		if (step.value !== 'loading') return;
		if (!readAppSignInAsk(window.location.search, window.location.host)) return void (step.value = 'bad-link');
		try {
			const me = await getMe();
			if (!me) return await toSignIn();
			email.value = me.email;
			step.value = me.emailVerified ? 'ask' : 'unverified';
		} catch {
			step.value = 'later';
		}
	}, { strategy: 'document-ready' });

	const press = $(async () => {
		const path = appSignInPath();
		const ask = readAppSignInAsk(window.location.search, window.location.host);
		if (step.value === 'sending' || !path) return;
		if (!ask) return void (step.value = 'bad-link');
		step.value = 'sending';
		try {
			// The cookie decides who is signed in. Another tab may have changed it since the address was shown.
			const me = await getMe();
			if (!me) return await toSignIn();
			if (me.email !== email.value) {
				email.value = me.email;
				step.value = me.emailVerified ? 'ask' : 'unverified';
				return;
			}
		} catch {
			return void (step.value = 'later');
		}
		const result = await askAppSignIn(path, ask);
		if (result.kind === 'go') window.location.replace(result.to);
		else if (result.kind === 'signed-out') await toSignIn();
		else step.value = result.kind;
	});

	const other = $(async () => {
		const out = await logout();
		clearCustomerCacheAfterMutation();
		if (out.ok) await toSignIn();
		else step.value = 'later';
	});

	if (!appSignInPath()) return notFoundMarkup('/sign-in/app/');
	const asking = step.value === 'ask' || step.value === 'sending';
	const again = step.value === 'later' && email.value !== '';
	return (
		<div class="bg-[var(--color-parchment)] flex items-start justify-center py-16 px-4 sm:px-6 lg:px-8">
			<div class="w-full max-w-md rounded-2xl p-8 text-center space-y-5" data-testid="app-sign-in" data-step={step.value}>
				<h1 class="text-2xl font-heading text-[var(--color-ink)]">
					{asking ? <>Sign in to the {identity.storeName} app on this device as <span class="break-all">{email.value}</span>?</> : `${identity.storeName} app`}
				</h1>
				{!asking && <p role="status" class="text-base text-[var(--color-ink-soft)]">{SAYS[step.value]}</p>}
				{asking && <p class="text-sm text-[var(--color-ink-soft)]">Only go on if you started this in the app yourself.</p>}
				{(asking || again) && (
					<button type="button" class="btn-primary btn-lg w-full min-h-[48px]" disabled={step.value === 'sending'} onClick$={press} data-testid="app-sign-in-go">
						{step.value === 'sending' ? 'Signing in…' : again ? 'Try again' : 'Sign in to the app'}
					</button>
				)}
				{step.value === 'ask' && (
					<div class="flex justify-center gap-6 text-sm">
						<button type="button" class="min-h-[44px] underline cursor-pointer text-[var(--color-accent)]" onClick$={other} data-testid="app-sign-in-other">Not you? Sign out</button>
						<button type="button" class="min-h-[44px] underline cursor-pointer text-[var(--color-accent)]" onClick$={() => { step.value = 'cancelled'; }} data-testid="app-sign-in-cancel">Cancel</button>
					</div>
				)}
			</div>
		</div>
	);
});
