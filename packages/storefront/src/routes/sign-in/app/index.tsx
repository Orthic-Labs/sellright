import { $, component$, useSignal, useVisibleTask$ } from '@qwik.dev/core';
import { routeLoader$, type RequestHandler } from '@qwik.dev/router';
import { AUTH_TOKEN, HOST_AUTH_TOKEN } from '~/constants';
import { logout } from '~/providers/shop/account/account';
import { bootstrapCustomer } from '~/providers/shop/account/bootstrap.server';
import { useStoreIdentityLoader } from '~/routes/layout';
import { clearCustomerCacheAfterMutation, getMe } from '~/services/customer';
import { appSetUpPath, appSignInPath, askAppSignIn, keepAppSignIn, needsSetUp, readAppSignInAsk, takeReadyAppSignIn } from '~/utils/app-sign-in';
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
export const useAppSignInCustomer = routeLoader$(async ({ headers, sharedMap, url }): Promise<{ step: Step; email: string; computer?: boolean } | null> => {
	if (!appSignInPath()) return null;
	const ask = readAppSignInAsk(url.search, url.host);
	if (!ask) return { step: 'bad-link', email: '' };
	try {
		const me = await bootstrapCustomer(headers, sharedMap);
		return { step: me.emailVerified ? 'ask' : 'unverified', email: me.email, computer: ask.redirect_uri.startsWith('http://127.') };
	} catch {
		return null;
	}
});

type Step = 'loading' | 'ask' | 'sending' | 'set-up' | 'bad-link' | 'unverified' | 'later';

const SAYS: Partial<Record<Step, string>> = {
	loading: 'One moment…',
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
		if (await needsSetUp(path)) return void (step.value = 'set-up');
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

	useVisibleTask$(async () => {
		if (!appSignInPath()) return;
		// Reached from the sign-in page without a new document, it would keep that page's headers.
		const loaded = performance.getEntriesByType('navigation')[0]?.name;
		if (loaded && new URL(loaded).pathname.replace(/\/$/, '') !== window.location.pathname.replace(/\/$/, '')) return window.location.reload();
		// Straight from the set-up, which this page sent the person to.
		if (step.value === 'ask' && takeReadyAppSignIn(window.location.search)) return void (await press());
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

	if (!appSignInPath()) return notFoundMarkup('/sign-in/app/');
	const asking = step.value === 'ask' || step.value === 'sending';
	const again = step.value === 'later' && email.value !== '';
	const button = 'btn-primary btn-lg w-full min-h-[48px]';
	return (
		<div class="bg-[var(--color-parchment)] flex items-start justify-center py-16 px-4 sm:px-6 lg:px-8">
			<div class="w-full max-w-md rounded-2xl p-8 text-center space-y-5" data-testid="app-sign-in" data-step={step.value}>
				<h1 class="text-2xl font-heading text-[var(--color-ink)]">
					{asking ? <>Continue as <span class="break-all">{email.value}</span>?</> : step.value === 'set-up' ? `Make your ${identity.storeName} first` : `${identity.storeName} app`}
				</h1>
				{step.value === 'set-up' && <p class="text-base text-[var(--color-ink-soft)]">There is nothing under this account yet. It takes a few steps, then you go back to the app.</p>}
				{!asking && step.value !== 'set-up' && <p role="status" class="text-base text-[var(--color-ink-soft)]">{SAYS[step.value]}</p>}
				{asking && known?.computer && <p class="text-sm text-[var(--color-ink-soft)]">Only go on if you started this in the {identity.storeName} app on this computer.</p>}
				{(asking || again) && (
					<button type="button" class={button} disabled={step.value === 'sending'} onClick$={press} data-testid="app-sign-in-go">
						{step.value === 'sending' ? 'One moment…' : again ? 'Try again' : 'Continue'}
					</button>
				)}
				{step.value === 'set-up' && (
					<button type="button" class={button} data-testid="app-sign-in-set-up" onClick$={() => { keepAppSignIn(window.location.search); window.location.assign(appSetUpPath() ?? '/'); }}>Start</button>
				)}
				{(step.value === 'ask' || step.value === 'set-up') && <button type="button" class="min-h-[44px] text-sm underline cursor-pointer text-[var(--color-accent)]" onClick$={other} data-testid="app-sign-in-other">Use another account</button>}
			</div>
		</div>
	);
});
