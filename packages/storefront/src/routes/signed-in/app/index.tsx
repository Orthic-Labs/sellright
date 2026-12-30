import { component$ } from '@qwik.dev/core';
import type { RequestHandler } from '@qwik.dev/router';
import { appSignInPath } from '~/utils/app-sign-in';
import { createSEOHead } from '~/utils/seo';
import { notFoundMarkup } from '../../[...catchall]/index';

export const head = createSEOHead({ title: 'Signed in', description: 'Go back to the app.', noindex: true });

export const onRequest: RequestHandler = ({ headers, status }) => {
	headers.set('Referrer-Policy', 'no-referrer');
	if (!appSignInPath()) status(404);
};

/** Where a phone lands whose browser did not hand the address over to the app. The query is the app's: never read here. */
export default component$(() => (appSignInPath() ? (
	<div class="bg-[var(--color-parchment)] flex items-start justify-center py-16 px-4" data-testid="app-signed-in">
		<h1 class="text-2xl font-heading text-[var(--color-ink)]">Go back to the app</h1>
	</div>
) : notFoundMarkup('/signed-in/app/')));
