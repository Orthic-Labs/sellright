// The sign-in page, also served as /login (routes/login): nothing in it may depend on which of the two it is.
import { $, component$, useServerData } from '@qwik.dev/core';
import { routeLoader$, useLocation, useNavigate } from '@qwik.dev/router';
import { SignInPanel } from '~/components/auth/SignInPanel';
import { useSignInConfig } from '~/utils/sign-in-config.loader';
import { goAfterSignIn } from '~/utils/sign-in-next';
import { GOOGLE_IDENTITY_SCRIPT_URL } from '~/config/google-signin';
import { noOutsideScripts } from '~/utils/no-outside-scripts';
import { socialSignInIdsForHost } from '~/utils/social-sign-in.server';
import { validatedRequestHost } from '~/utils/trusted-request.server';
export { head } from './seo';
export { useSignInConfig };

/** Empty = Google sign-in off for THIS request's host: no button, no Google script, no Google origins in the CSP (the
 *  CSP in entry.express.tsx makes the same per-host decision from the same function). */
export const useGoogleClientId = routeLoader$(async ({ request }) =>
	(await socialSignInIdsForHost(
		validatedRequestHost({ host: request.headers.get('host') ?? undefined, 'x-forwarded-host': request.headers.get('x-forwarded-host') ?? undefined }),
	)).google,
	// Serialized into the page: read after load, the default ('never') re-fetched it and re-ran the route's loaders (#362).
	{ serializationStrategy: 'always' },
);

/** Empty = Apple sign-in off for THIS request's host (same per-host decision the CSP makes in entry.express.tsx). */
export const useAppleClientId = routeLoader$(async ({ request }) =>
	(await socialSignInIdsForHost(
		validatedRequestHost({ host: request.headers.get('host') ?? undefined, 'x-forwarded-host': request.headers.get('x-forwarded-host') ?? undefined }),
	)).apple,
	// Serialized into the page: read after load, the default ('never') re-fetched it and re-ran the route's loaders (#362).
	{ serializationStrategy: 'always' },
);

export default component$(() => {
	const navigate = useNavigate();
	const location = useLocation();
	const googleClientId = useGoogleClientId();
	const appleClientId = useAppleClientId();
	const signInConfig = useSignInConfig();
	const nonce = useServerData<string>('nonce');
	const goOn = $(() => goAfterSignIn(navigate, signInConfig.value.afterSignInUrl));

	return (
		<div class="min-h-screen bg-[var(--color-parchment)] flex items-start justify-center py-16 px-4 sm:px-6 lg:px-8">
			<div class="w-full max-w-md">
				{/* Google's library is asked for with the page, not after its code (loadLibrary then takes it from the cache). */}
				{googleClientId.value && !noOutsideScripts() && <link rel="preload" as="script" href={GOOGLE_IDENTITY_SCRIPT_URL} nonce={nonce} />}
				<div class="bg-[var(--color-parchment)] rounded-2xl p-8 shadow-sm">
					<SignInPanel
						methods={{ ...signInConfig.value, google: googleClientId.value, apple: appleClientId.value }}
						initialView={location.url.searchParams.get('view') === 'signup' ? 'signup' : 'signin'}
						onDone$={goOn}
					/>
				</div>
			</div>
		</div>
	);
});
