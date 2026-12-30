import { $, component$, useSignal, useVisibleTask$ } from '@qwik.dev/core';
import type { RequestHandler } from '@qwik.dev/router';
import { useStoreIdentityLoader } from '~/routes/layout';
import { appSignInPath, askedByApp, goOnToApp } from '~/utils/app-sign-in';
import { createSEOHead } from '~/utils/seo';
import { notFoundMarkup } from '../../[...catchall]/index';

export const head = createSEOHead({ title: 'Signed in', description: 'Go back to the app.', noindex: true });

export const onRequest: RequestHandler = ({ headers, status }) => {
	headers.set('Referrer-Policy', 'no-referrer');
	if (!appSignInPath()) status(404);
};

/** Where a phone lands whose browser did not hand the address over to the app. The query is the app's: never read here. */
export default component$(() => {
	const { storeName } = useStoreIdentityLoader().value.identity;
	const asked = useSignal(false);
	const busy = useSignal(false);
	const failed = useSignal(false);
	useVisibleTask$(() => void (asked.value = askedByApp() !== null), { strategy: 'document-ready' });
	/** A new answer to the same question: the one in this address is good for a minute only. Without the question's own page having been answered there is none. */
	const again = $(async () => {
		const search = askedByApp();
		if (busy.value || !search) return;
		busy.value = true;
		failed.value = !(await goOnToApp(search));
		if (failed.value) busy.value = false;
	});
	if (!appSignInPath()) return notFoundMarkup('/signed-in/app/');
	return (
		<div class="bg-[var(--color-parchment)] flex items-start justify-center py-16 px-4" data-testid="app-signed-in">
			<div class="w-full max-w-md p-8 text-center space-y-5">
				<h1 class="text-2xl font-heading text-[var(--color-ink)]">You are signed in</h1>
				{asked.value && (
					<button type="button" class="btn-primary btn-lg w-full min-h-[48px]" disabled={busy.value} onClick$={again} data-testid="app-signed-in-again">
						{busy.value ? 'One moment…' : `Open ${storeName}`}
					</button>
				)}
				<p class="text-base text-[var(--color-ink-soft)]" role="status">
					{failed.value ? 'That did not work. ' : asked.value ? `If ${storeName} does not open, go back` : 'Go back'} to the {storeName} app and sign in there once more. You will not have to type anything again.
				</p>
			</div>
		</div>
	);
});
