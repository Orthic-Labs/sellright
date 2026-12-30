import { $, component$, useSignal, useVisibleTask$ } from '@qwik.dev/core';
import { PasskeyOffer } from '~/components/auth/PasskeyOffer';
import { SignInError } from '~/components/auth/SignInError';
import { loginWithGoogle } from '~/providers/shop/account/google-auth';
import { takeGoogleReturn } from '~/providers/shop/account/google-redirect';
import { passkeyOfferDue, platformAuthenticator } from '~/providers/shop/account/passkey-offer';
import { createSEOHead } from '~/utils/seo';
import { useSignInConfig } from '~/utils/sign-in-config.loader';
import { goAfterSignIn, signInHref } from '~/utils/sign-in-next';
export { useSignInConfig };

export const head = createSEOHead({ title: 'Signing in', description: 'Signing you in.', noindex: true });

/** Where Google's page comes back to (providers/shop/account/google-redirect.ts). After the token it is any other sign-in. */
export default component$(() => {
	const signInConfig = useSignInConfig();
	const passkeyProof = useSignal('');
	const error = useSignal('');
	const retry = useSignal('/sign-in/');
	/** The page the login modal was opened on. */
	const page = useSignal('');
	const taken = useSignal(false);

	const goOn = $(() => goAfterSignIn((to) => window.location.assign(page.value || to), signInConfig.value.afterSignInUrl));

	useVisibleTask$(async () => {
		if (taken.value) return;
		taken.value = true;
		const back = takeGoogleReturn();
		page.value = back.page ?? '';
		const next = back.next ?? '';
		// As on /sign-in: `?next=` in the address says where to go, and that no passkey is offered on the way.
		if (next) window.history.replaceState(window.history.state, '', `${window.location.pathname}?next=${encodeURIComponent(next)}`);
		retry.value = signInHref(next || page.value);
		if (!back.ok) {
			error.value = back.message;
			return;
		}
		const platform = platformAuthenticator();
		const result = await loginWithGoogle(back.credential, back.nonce);
		if (!result.ok) {
			error.value = result.message;
			return;
		}
		if (result.passkeyProof && (await passkeyOfferDue(signInConfig.value.passkeys, platform))) passkeyProof.value = result.passkeyProof;
		else await goOn();
	}, { strategy: 'document-ready' });

	return (
		<div class="min-h-screen bg-[var(--color-parchment)] flex items-start justify-center py-16 px-4 sm:px-6 lg:px-8">
			<div class="w-full max-w-md">
				<div class="bg-[var(--color-parchment)] rounded-2xl p-8 shadow-sm text-center">
					{passkeyProof.value && <PasskeyOffer proof={passkeyProof.value} onDone$={goOn} />}
					{!passkeyProof.value && !error.value && (
						<p class="text-sm text-[var(--color-ink-soft)]" role="status">Signing you in…</p>
					)}
					{error.value && (
						<div class="space-y-5">
							<SignInError message={error.value} />
							<a href={retry.value} id="back-to-sign-in" class="text-sm text-[var(--color-accent)] underline">Back to sign in</a>
						</div>
					)}
				</div>
			</div>
		</div>
	);
});
