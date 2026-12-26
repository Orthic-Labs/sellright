import { $, component$, useSignal } from '@qwik.dev/core';
import { Link } from '@qwik.dev/router';
import { XCircleIcon } from '~/platform/gateway';
import { resetPassword } from '~/providers/shop/account/account';
import { MIN_PASSWORD_LENGTH } from '~/components/auth/signup-flow';
import { createSEOHead } from '~/utils/seo';
import { theme } from '~/theme/theme.config';

export const head = () => {
	return createSEOHead({
		title: 'Reset Password',
		description: `Set a new password for your ${theme.storeName} account.`,
		noindex: true,
	});
};

export default component$(() => {
	const password = useSignal('');
	const error = useSignal('');
	const badLink = useSignal(false);
	const refused = useSignal(false); // by the server; a password that is too short was never sent
	const isLoading = useSignal(false);
	const loadingMessage = useSignal('Resetting...');

	const reset = $(async () => {
		error.value = '';
		refused.value = false;
		badLink.value = false;
		if (password.value.length < MIN_PASSWORD_LENGTH) {
			error.value = `Password must be at least ${MIN_PASSWORD_LENGTH} characters.`;
			return;
		}
		isLoading.value = true;

		try {
			const token = new URLSearchParams(window.location.search).get('token');
			if (!token) {
				badLink.value = true;
				error.value = 'This address has no reset link in it. Use the link from your email.';
				isLoading.value = false;
				return;
			}

			loadingMessage.value = 'Verifying token...';

			const result = await resetPassword(token, password.value);

			if (!result.ok) {
				refused.value = true;
				badLink.value = result.code === 'invalid_token';
				error.value = badLink.value ? 'This link was used before, has expired or is not complete.' : 'Please try again in a moment.';
				isLoading.value = false;
			} else {
				// the previous platform signed the shopper in here (O/routes/password-reset/index.tsx:35-45). This API revokes every
				// session on reset and returns no session, so show success and send them to sign in with the new password.
				loadingMessage.value = 'Success! Redirecting...';
				window.location.href = '/sign-in?reset=success';
			}
		} catch {
			error.value = 'An error occurred while resetting your password. Please try again.';
			isLoading.value = false;
		}
	});

	return (
		<div class="flex flex-col justify-center py-12 sm:px-6 lg:px-8">
			<div class="mt-8 sm:mx-auto sm:w-full sm:max-w-md">
				<div class="bg-white py-8 px-4 shadow sm:rounded-lg sm:px-10">
					<h2 class="mt-6 text-center text-3xl text-gray-900">Reset password</h2>
					<p class="mt-2 text-center text-sm text-gray-600">Choose a new password</p>

							<div>
								<div class="mt-1 mb-8">
									<input
										type="password"
										value={password.value}
										required
										onInput$={(_, el) => (password.value = el.value)}
										onKeyUp$={(ev, el) => {
											error.value = '';
											if (ev.key === 'Enter' && !!el.value) {
												reset();
											}
										}}
										class="appearance-none block w-full px-3 py-2 border border-gray-300 rounded-md shadow-sm placeholder-gray-400 focus:outline-none focus:ring-primary-500 focus:border-primary-500 sm:text-sm"
									/>
								</div>
							</div>
							{error.value !== '' && (
								<div class="rounded-md bg-red-50 p-4 mb-8">
									<div class="flex">
										<div class="flex-shrink-0">
											<XCircleIcon />
										</div>
										<div class="ml-3">
											{refused.value && <h3 class="mb-2 text-sm font-medium text-red-800">Your password was not changed</h3>}
											<p class="text-sm text-red-700">{error.value}</p>
											{badLink.value && <Link href="/forgot-password/" class="mt-2 inline-block text-sm font-medium text-red-800 underline">Ask for a new link</Link>}
										</div>
									</div>
								</div>
							)}
							<div>
								<button
									class="w-full flex justify-center py-2 px-4 border border-transparent rounded-md shadow-sm text-sm font-medium text-white bg-[var(--color-accent)] hover:bg-black focus:outline-none focus:ring-2 focus:ring-offset-2 focus:ring-gray-500 disabled:opacity-50 disabled:cursor-not-allowed"
									onClick$={reset}
									disabled={isLoading.value}
								>
									{isLoading.value ? (
										<>
											<svg class="animate-spin -ml-1 mr-3 h-5 w-5 text-white" xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24">
												<circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4"></circle>
												<path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"></path>
											</svg>
											{loadingMessage.value}
										</>
									) : (
										'Reset password'
									)}
								</button>
							</div>
				</div>
			</div>
		</div>
	);
});