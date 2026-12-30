// Every way to sign in, sign up and reset a password: the sign-in page and the login modal are this component in two frames.
import { $, component$, useSignal, useVisibleTask$, type QRL } from '@qwik.dev/core';
import { browserSupportsWebAuthn } from '@simplewebauthn/browser';
import { checkEmailStatus } from '~/providers/shop/account/check-email';
import { registerCustomerFromSignup } from './signup-flow';
import { consumeMagicLinkCode, login, passwordResetFailureMessage, requestMagicLink, requestPasswordReset, resendVerification } from '~/providers/shop/account/account';
import { loginWithGoogle, renderGoogleButton } from '~/providers/shop/account/google-auth';
import { startGoogleRedirect } from '~/providers/shop/account/google-redirect';
import { loginWithApple, preloadAppleSdk, signInWithApple } from '~/providers/shop/account/apple-auth';
import { loginWithPasskey } from '~/providers/shop/account/passkeys';
import { passkeyOfferDue, platformAuthenticator } from '~/providers/shop/account/passkey-offer';
import { PasskeyOffer } from './PasskeyOffer';
import { SignInError } from './SignInError';
import { noOutsideScripts } from '~/utils/no-outside-scripts';
import { signInReturnPath, type SignInMethods } from '~/utils/sign-in-next';

/** VITE_ACCOUNT_PASSWORD_NOTE: for a store whose customers have a second password elsewhere, what this one is for. */
const PASSWORD_NOTE = import.meta.env.VITE_ACCOUNT_PASSWORD_NOTE || '';
const PASSWORD_LABEL = PASSWORD_NOTE ? 'Account password' : 'Password';
const TURNSTILE_SITE_KEY = import.meta.env.VITE_TURNSTILE_SITE_KEY || '';
export type SignInView = 'signin' | 'signup' | 'success' | 'reset-sent' | 'magic-sent' | 'verify-needed' | 'setup';

export interface SignInPanelProps {
	/** What this store offers, as the server read it: no button appears late. */
	methods: SignInMethods;
	initialView?: SignInView;
	/** In the modal: own element ids, and focus follows the view. */
	modal?: boolean;
	/** False at checkout: no passkey offer. */
	offer?: boolean;
	/** Signed in, before the offer. */
	onSession$?: QRL<() => unknown>;
	/** Signed in and done: leave. */
	onDone$: QRL<() => unknown>;
}

const EMAIL_RE = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;
const BAD_CREDENTIALS_HINT = "That email and password don't match.";
const TOKEN_MISSING_HINT = 'Complete the verification above to continue.';
const TOKEN_FAILED_HINT = "Verification couldn't load. Refresh the page or try another browser.";

const PRIMARY =
	'w-full flex justify-center py-3 px-4 border border-transparent rounded-md shadow-sm text-sm font-medium text-white bg-[var(--color-accent)] hover:bg-[var(--color-accent-hover)] focus:outline-hidden focus:ring-2 focus:ring-offset-2 focus:ring-[var(--color-accent)] transition-colors cursor-pointer btn-ready';
const INPUT =
	'mt-1 appearance-none block w-full px-3 py-2.5 border border-[var(--color-card-border)] rounded-md shadow-xs placeholder-[var(--color-ink-muted)] focus:outline-hidden focus:ring-2 focus:ring-[var(--color-accent)] focus:border-[var(--color-ink-soft)] sm:text-sm bg-white';

const PROVIDER_BUTTON =
	'w-full flex justify-center py-3 px-4 border border-[var(--color-card-border)] rounded-md shadow-sm text-sm font-medium text-[var(--color-ink)] bg-white hover:bg-[var(--color-parchment)] focus:outline-hidden focus:ring-2 focus:ring-offset-2 focus:ring-[var(--color-accent)] transition-colors cursor-pointer disabled:opacity-60';
const APPLE_BUTTON =
	'w-full flex justify-center py-3 px-4 border border-black rounded-md shadow-sm text-sm font-medium text-white bg-black hover:bg-[var(--color-ink)] focus:outline-hidden focus:ring-2 focus:ring-offset-2 focus:ring-[var(--color-accent)] transition-colors cursor-pointer disabled:opacity-60';

export const SignInPanel = component$<SignInPanelProps>((props) => {
	const root = useSignal<HTMLElement>();
	/** The modal can lie over the sign-in page: its element ids are its own. */
	const pre = props.modal ? 'login-' : '';
	/** Set once signed in, when this device is asked to take a passkey before going on. */
	const passkeyOffer = useSignal<{ password?: string; proof?: string }>();

	// `?view=signup` opens the sign-up form; rendered by the server, so the sign-in form never shows first.
	const view = useSignal<SignInView>(props.initialView ?? 'signin');
	const email = useSignal('');
	const password = useSignal('');
	const confirmPassword = useSignal('');
	const firstName = useSignal('');
	const lastName = useSignal('');
	const rememberMe = useSignal(true);
	const error = useSignal('');
	const loading = useSignal(false);
	const turnstileToken = useSignal('');
	const widgetError = useSignal(false);
	const widgetId = useSignal<string>();
	/** Filled only by a form filler; the email check refuses then. */
	const honeypot = useSignal('');
	/** The one address already asked about, so that it is asked once. */
	const asked = useSignal<{ email: string; setup: boolean }>();
	/** Set when the shopper lands here from a completed password reset (/password-reset redirects with ?reset=success). */
	const passwordResetDone = useSignal(false);
	useVisibleTask$(() => {
		passwordResetDone.value = new URLSearchParams(globalThis.location?.search ?? '').get('reset') === 'success';
	});
	const resendLoading = useSignal(false);
	const resendSent = useSignal(false);
	/** Passwordless sign-in links and passkeys, as the store has them on: in the server's HTML, asked of nobody here. */
	const magicLinkEnabled = props.methods.magicLink;
	// The one-time code typed on the check-email screen (#350), for where the emailed link cannot open this browser.
	const magicCode = useSignal('');
	const magicCodeError = useSignal('');
	const magicCodeBusy = useSignal(false);

	/** A browser without WebAuthn gets no passkey button: hidden before paint (entry.ssr's NO_WEBAUTHN_SCRIPT), then taken out. */
	// In the modal the browser is at hand at once, so nothing is taken away after it is shown.
	const passkeyUnsupported = useSignal<boolean>(!!props.modal && typeof window !== 'undefined' && !(window as { PublicKeyCredential?: unknown }).PublicKeyCredential);
	const resetChallenge = $(() => {
		turnstileToken.value = '';
		if (widgetId.value) (window as any).turnstile?.reset(widgetId.value);
	});

	useVisibleTask$(() => {
		passkeyUnsupported.value = !browserSupportsWebAuthn();
	});

	/** Google's library failed to load or timed out: say so and offer a retry rather than leave a blank area. */
	const googleUnavailable = useSignal(false);
	const googleAttempt = useSignal(0);

	const goOn = $(async () => {
		await props.onSession$?.();
		await props.onDone$();
	});
	/** A sign-in that used no passkey: offer one if that is due and there is something to add it with, else go on. */
	const signedIn = $(async (platform: Promise<boolean>, by: { password?: string; proof?: string }) => {
		await props.onSession$?.();
		if (props.offer !== false && (by.password || by.proof) && (await passkeyOfferDue(props.methods.passkeys, platform))) passkeyOffer.value = by;
		else await props.onDone$();
	});

	const handleGoogleCredential = $(async (credential: string) => {
		if (loading.value) return;
		error.value = '';
		loading.value = true;
		const platform = platformAuthenticator();
		const result = await loginWithGoogle(credential);
		if (result.ok) {
			await signedIn(platform, { proof: result.passkeyProof });
			return;
		}
		error.value = result.message;
		loading.value = false;
	});

	const handlePasskey = $(async () => {
		if (loading.value) return;
		error.value = '';
		loading.value = true;
		// Modal only, like GitHub: no conditional (autofill) ceremony runs in the background, because aborting it to start
		// this one breaks extension-based passkey providers (NordPass, 1Password, Bitwarden).
		const result = await loginWithPasskey();
		if (result.ok) {
			await goOn();
			return;
		}
		error.value = result.message;
		loading.value = false;
	});

	const appleUnavailable = useSignal(false);
	// Load Apple's SDK once the Apple button is on screen, so the click can open Apple's popup immediately (Safari blocks
	// popups opened after an async script download).
	useVisibleTask$(({ track }) => {
		if (track(() => props.methods.apple)) void preloadAppleSdk();
	});
	const handleApple = $(async () => {
		if (loading.value) return;
		error.value = '';
		appleUnavailable.value = false;
		loading.value = true;
		const outcome = await signInWithApple(props.methods.apple);
		if (outcome.status === 'cancelled') {
			loading.value = false;
			return;
		}
		if (outcome.status === 'unavailable') {
			appleUnavailable.value = true;
			loading.value = false;
			return;
		}
		const platform = platformAuthenticator();
		const result = await loginWithApple(outcome.identityToken);
		if (result.ok) {
			await signedIn(platform, { proof: result.passkeyProof });
			return;
		}
		error.value = result.message;
		loading.value = false;
	});

	// Google sign-in: the button lives in the sign-in view only, so it is rendered again whenever that view returns.
	useVisibleTask$(async ({ track }) => {
		const current = track(() => view.value);
		track(() => googleAttempt.value);
		const clientId = props.methods.google;
		if (noOutsideScripts() || !clientId || current !== 'signin') return;
		const container = document.getElementById(`${pre}google-signin-button`);
		if (!container) return;
		googleUnavailable.value = false;
		googleUnavailable.value = !(await renderGoogleButton(container, clientId, handleGoogleCredential));
	});

	/** Without outside script: Google's own page, which comes back to /sign-in/google/. */
	const handleGoogleRedirect = $(() => {
		if (loading.value) return;
		loading.value = true;
		const here = window.location.pathname + window.location.search + window.location.hash;
		// From the modal the visitor comes back to this page; at checkout as a `next`, so that no passkey is offered.
		startGoogleRedirect(props.methods.google, !props.modal ? { next: signInReturnPath() } : props.offer === false ? { next: here } : { page: here });
	});

	// In the modal, focus goes into each view as it is shown.
	useVisibleTask$(({ track }) => {
		track(() => view.value);
		track(() => passkeyOffer.value);
		if (props.modal) root.value?.querySelector<HTMLElement>('input:not([type="checkbox"]):not([tabindex="-1"]), button')?.focus();
	}, { strategy: 'document-ready' });

	// Turnstile: one widget for the whole screen. Script or render failure is shown to the shopper, never silent.
	useVisibleTask$(({ cleanup }) => {
		if (!TURNSTILE_SITE_KEY) return;
		cleanup(() => {
			if (widgetId.value) (window as any).turnstile?.remove(widgetId.value);
		});
		const fail = () => {
			widgetError.value = true;
		};
		(window as any).onTurnstileLoad = () => {
			const container = document.getElementById(`${pre}turnstile-container`);
			if (!container || !(window as any).turnstile) return fail();
			try {
				widgetId.value = (window as any).turnstile.render(container, {
					sitekey: TURNSTILE_SITE_KEY,
					theme: 'light',
					callback: (token: string) => {
						turnstileToken.value = token;
					},
					'expired-callback': () => {
						turnstileToken.value = '';
					},
					'error-callback': fail,
				});
			} catch {
				fail();
			}
		};
		if ((window as any).turnstile) return void (window as any).onTurnstileLoad(); // loaded by a form on an earlier page
		const script = document.createElement('script');
		script.src = 'https://challenges.cloudflare.com/turnstile/v0/api.js?onload=onTurnstileLoad';
		script.async = true;
		script.onerror = fail;
		document.head.appendChild(script);
	});

	/** A token is spent by each request: waits for the widget's next one. */
	const freshToken = $(async () => {
		for (let i = 0; i < 100 && !turnstileToken.value && !widgetError.value; i++) await new Promise((r) => setTimeout(r, 100));
		return !!turnstileToken.value;
	});
	/** An imported account without a password, which no password can ever open. Asked only after a failed sign-in or a reset. */
	const needsPassword = $(async () => {
		const address = email.value.trim();
		if (asked.value?.email !== address) {
			if (TURNSTILE_SITE_KEY && !(await freshToken())) return false;
			const { needsPasswordSetup } = await checkEmailStatus(address, turnstileToken.value, honeypot.value);
			asked.value = { email: address, setup: needsPasswordSetup };
			await resetChallenge();
		}
		return asked.value.setup;
	});
	const sendReset = $(async () => {
		// The API answers 200 whether or not an account exists, so only a 200 is shown as "check your email";
		// a 403/429/transport failure is shown as the failure it is (previous-platform parity, #389).
		const result = await requestPasswordReset(email.value.trim(), turnstileToken.value);
		await resetChallenge();
		if (result.ok) view.value = 'reset-sent';
		else error.value = passwordResetFailureMessage(result);
		loading.value = false;
	});

	// Readiness mirrors the handler guards, so a grey button never submits and a ready one always does.
	const tokenOk = !TURNSTILE_SITE_KEY || turnstileToken.value.length > 0;
	const emailReady = EMAIL_RE.test(email.value.trim());
	const signinReady = emailReady && password.value.trim().length > 0;
	const signupReady =
		emailReady &&
		(!!PASSWORD_NOTE || (firstName.value.trim().length > 0 && lastName.value.trim().length > 0)) &&
		password.value.length >= 8 &&
		password.value === confirmPassword.value;

	const handleSignIn = $(async () => {
		if (!(EMAIL_RE.test(email.value.trim()) && password.value.trim().length > 0 && (!TURNSTILE_SITE_KEY || turnstileToken.value.length > 0)) || loading.value) return;
		error.value = '';
		loading.value = true;
		const platform = platformAuthenticator();
		const typedPassword = password.value;
		const result = await login(email.value.trim(), typedPassword, {
			turnstileToken: turnstileToken.value,
			rememberMe: rememberMe.value,
		});
		if (result.ok) {
			await signedIn(platform, { password: typedPassword });
			return;
		}
		await resetChallenge();
		if (result.code === 'not_verified') {
			if (view.value === 'success' || view.value === 'verify-needed') error.value = 'Your address is not confirmed yet. Open the link in the email first.';
			view.value = 'verify-needed';
		} else if (result.code === 'invalid_credentials' && (await needsPassword())) {
			view.value = 'setup';
		} else if (result.code === 'invalid_credentials') {
			// One generic message for every credential failure: never reveal whether the account exists.
			error.value = magicLinkEnabled
				? `${BAD_CREDENTIALS_HINT} Reset your password or email yourself a sign-in link.`
				: `${BAD_CREDENTIALS_HINT} Reset your password.`;
		} else {
			error.value = result.message;
		}
		loading.value = false;
	});

	const handleSignUp = $(async () => {
		if (!(EMAIL_RE.test(email.value.trim()) && (!!PASSWORD_NOTE || (firstName.value.trim().length > 0 && lastName.value.trim().length > 0)) && password.value.length >= 8 && password.value === confirmPassword.value && (!TURNSTILE_SITE_KEY || turnstileToken.value.length > 0)) || loading.value) return;
		error.value = '';
		loading.value = true;
		const result = await registerCustomerFromSignup({
			email: email.value,
			password: password.value,
			confirmPassword: confirmPassword.value,
			firstName: firstName.value,
			lastName: lastName.value,
			nameless: !!PASSWORD_NOTE,
			turnstileToken: turnstileToken.value,
		});
		await resetChallenge();
		if (result.step === 'success') view.value = 'success';
		else if (result.step === 'signin') view.value = 'signin';
		if (result.error) error.value = result.error;
		loading.value = false;
	});

	/** What a link under the form needs first: said, with the cursor in the field. */
	const askEmail = $((message: string) => {
		error.value = message;
		root.value?.querySelector<HTMLInputElement>('input[type="email"]')?.focus();
	});
	const handleForgotPassword = $(async () => {
		if (loading.value) return;
		error.value = '';
		if (!email.value.trim()) return void (await askEmail('Enter your email address above, then choose Reset it.'));
		if (!EMAIL_RE.test(email.value.trim())) return void (await askEmail('Please enter a valid email address.'));
		if (TURNSTILE_SITE_KEY && !turnstileToken.value) { error.value = TOKEN_MISSING_HINT; return; }
		loading.value = true;
		if (await needsPassword()) {
			view.value = 'setup';
			loading.value = false;
		} else if (TURNSTILE_SITE_KEY && !(await freshToken())) {
			error.value = TOKEN_MISSING_HINT;
			loading.value = false;
		} else await sendReset();
	});
	/** The one button of the "Set your password" step. */
	const handleSetPassword = $(async () => {
		if (loading.value || (TURNSTILE_SITE_KEY && !turnstileToken.value)) return;
		error.value = '';
		loading.value = true;
		await sendReset();
	});

	const handleMagicLink = $(async () => {
		if (loading.value) return;
		error.value = '';
		if (!EMAIL_RE.test(email.value.trim())) return void (await askEmail(email.value.trim() ? 'Please enter a valid email address.' : 'Enter your email address, then choose the link again.'));
		if (TURNSTILE_SITE_KEY && !turnstileToken.value) return void (error.value = TOKEN_MISSING_HINT);
		loading.value = true;
		// Enumeration-safe on the API side (identical 200 for an unknown address) — so is the screen that follows.
		const result = await requestMagicLink(email.value.trim(), turnstileToken.value);
		await resetChallenge();
		loading.value = false;
		if (result.ok) view.value = 'magic-sent';
		else error.value = result.message;
	});

	const handleMagicCode = $(async () => {
		const code = magicCode.value.replace(/[\s-]/g, '');
		if (magicCodeBusy.value || !/^\d{6}$/.test(code)) return;
		magicCodeError.value = '';
		magicCodeBusy.value = true;
		const platform = platformAuthenticator();
		const result = await consumeMagicLinkCode(email.value.trim(), code);
		if (result.ok) {
			await signedIn(platform, { proof: result.passkeyProof });
			return;
		}
		magicCodeError.value = result.code === 'invalid_token'
			? 'That code is wrong, expired, or already used. Use the newest email, or go back and ask for a new one.'
			: result.message;
		magicCodeBusy.value = false;
	});

	const goToView = $((next: SignInView) => {
		error.value = '';
		password.value = '';
		confirmPassword.value = '';
		firstName.value = '';
		lastName.value = '';
		resendSent.value = false;
		view.value = next;
	});

	const handleResendVerification = $(async () => {
		if (!(EMAIL_RE.test(email.value.trim()) && (!TURNSTILE_SITE_KEY || turnstileToken.value.length > 0)) || resendLoading.value) return;
		resendLoading.value = true;
		await resendVerification(email.value.trim(), turnstileToken.value);
		await resetChallenge();
		resendLoading.value = false;
		resendSent.value = true;
	});

	const showWidget = view.value === 'signin' || view.value === 'signup' || view.value === 'success' || view.value === 'verify-needed' || view.value === 'setup';
	const hint = (fieldsReady: boolean) => {
		if (widgetError.value) return TOKEN_FAILED_HINT;
		if (fieldsReady && !tokenOk) return TOKEN_MISSING_HINT;
		return '';
	};
	const primaryHint = hint(view.value === 'signup' ? signupReady : signinReady);

	return (
		<div ref={root} data-testid="sign-in-panel" data-view={view.value}>
			{passkeyOffer.value && <PasskeyOffer password={passkeyOffer.value.password} proof={passkeyOffer.value.proof} onDone$={props.onDone$} />}
			{!passkeyOffer.value && (
				<>
				{view.value === 'signin' && (
					<div>
						<div class="text-center mb-8">
							<h1 class="font-heading text-2xl font-bold text-[var(--color-ink)]">Sign in</h1>
							<p class="mt-2 text-sm text-[var(--color-ink-soft)]">Welcome back</p>
						</div>
						{passwordResetDone.value && (
							<p class="mb-5 rounded-md bg-green-50 p-3 text-sm text-green-800" role="status" data-testid="password-reset-success">
								Your password has been updated. Sign in with your new password.
							</p>
						)}
						<div class="space-y-5">
							<input type="text" name="website" autoComplete="off" tabIndex={-1} aria-hidden="true" class="!absolute !-left-[9999px] !h-0 !w-0 !overflow-hidden" value={honeypot.value} onInput$={(_, el) => (honeypot.value = el.value)} />
							<div>
								<label class="block text-sm font-medium text-[var(--color-ink-soft)]">Email address</label>
								<input
									type="email"
									autoComplete="email"
									autoFocus
									value={email.value}
									onInput$={(_, el) => (email.value = el.value)}
									class={INPUT}
									placeholder="you@example.com"
								/>
							</div>
							<div>
								<label class="block text-sm font-medium text-[var(--color-ink-soft)]">{PASSWORD_LABEL}</label>
								<input
									type="password"
									autoComplete="current-password"
									value={password.value}
									onInput$={(_, el) => (password.value = el.value)}
									onKeyUp$={(ev) => {
										if (ev.key === 'Enter') handleSignIn();
									}}
									class={INPUT}
								/>
							</div>
							<label class="flex items-center gap-2 text-sm text-[var(--color-ink-soft)] cursor-pointer">
								<input
									type="checkbox"
									checked
									onChange$={(_, el) => (rememberMe.value = el.checked)}
									class="h-4 w-4 text-[var(--color-accent)] focus:ring-[var(--color-accent)] border-[var(--color-card-border)] rounded-sm"
								/>
								{PASSWORD_NOTE ? 'Keep me signed in to my account' : 'Remember me'}
							</label>
						</div>
					</div>
				)}

				{view.value === 'signup' && (
					<div>
						<div class="text-center mb-8">
							<h1 class="font-heading text-2xl font-bold text-[var(--color-ink)]">Create your account</h1>
						</div>
						{/* The same press makes an account or finds one. Google's own button (its script) stays on the sign-in form: there is one of it per page. */}
						{props.methods.google && noOutsideScripts() && (
							<div class="space-y-3 mb-5">
								<button type="button" data-testid="google-signup-button" onClick$={handleGoogleRedirect} disabled={loading.value} class={PROVIDER_BUTTON}>
									Continue with Google
								</button>
								<div class="flex items-center gap-3">
									<div class="h-px flex-1 bg-[var(--color-card-border)]"></div>
									<span class="text-xs text-[var(--color-ink-soft)]">or with your email</span>
									<div class="h-px flex-1 bg-[var(--color-card-border)]"></div>
								</div>
							</div>
						)}
						<div class="space-y-5">
							{/* Without the names where nothing is delivered: fewer fields before the first press. */}
							{!PASSWORD_NOTE && <div class="grid grid-cols-2 gap-4">
								<div>
									<label class="block text-sm font-medium text-[var(--color-ink-soft)]">First name</label>
									<input type="text" autoComplete="given-name" autoFocus value={firstName.value} onInput$={(_, el) => (firstName.value = el.value)} class={INPUT} />
								</div>
								<div>
									<label class="block text-sm font-medium text-[var(--color-ink-soft)]">Last name</label>
									<input type="text" autoComplete="family-name" value={lastName.value} onInput$={(_, el) => (lastName.value = el.value)} class={INPUT} />
								</div>
							</div>}
							<div>
								<label class="block text-sm font-medium text-[var(--color-ink-soft)]">Email address</label>
								<input type="email" autoComplete="email" autoFocus={!!PASSWORD_NOTE} value={email.value} onInput$={(_, el) => (email.value = el.value)} class={INPUT} placeholder="you@example.com" />
							</div>
							<div>
								<label class="block text-sm font-medium text-[var(--color-ink-soft)]">{PASSWORD_LABEL}</label>
								<input type="password" autoComplete="new-password" value={password.value} onInput$={(_, el) => (password.value = el.value)} class={INPUT} />
								{PASSWORD_NOTE && <p class="mt-1.5 text-sm text-[var(--color-ink-soft)]" data-testid="password-note">{PASSWORD_NOTE}</p>}
							</div>
							<div>
								<label class="block text-sm font-medium text-[var(--color-ink-soft)]">Confirm {PASSWORD_LABEL.toLowerCase()}</label>
								<input
									type="password"
									autoComplete="new-password"
									value={confirmPassword.value}
									onInput$={(_, el) => (confirmPassword.value = el.value)}
									onKeyUp$={(ev) => {
										if (ev.key === 'Enter') handleSignUp();
									}}
									class={INPUT}
								/>
							</div>
						</div>
					</div>
				)}

				{/* The widget's height is held from the server's HTML, so that nothing under it moves when it arrives. */}
				<div id={`${pre}turnstile-container`} class={showWidget && TURNSTILE_SITE_KEY ? 'flex justify-center mt-5 min-h-[65px] leading-[0]' : 'hidden'}></div>

				{showWidget && error.value && (
					<div class="mt-5">
						<SignInError message={error.value} />
					</div>
				)}

				{view.value === 'signin' && (
					<div class="mt-5 space-y-3">
						<button
							key={`signin-submit-${loading.value}`}
							onClick$={handleSignIn}
							disabled={loading.value}
							aria-disabled={(signinReady && tokenOk) ? 'false' : 'true'}
							class={PRIMARY}
						>
							{loading.value ? 'Signing in...' : 'Sign in'}
						</button>
						{primaryHint && <p class="text-xs text-[var(--color-ink-soft)] text-center">{primaryHint}</p>}
						{props.methods.google && (
							<>
								<div class="flex items-center gap-3">
									<div class="h-px flex-1 bg-[var(--color-card-border)]"></div>
									<span class="text-xs text-[var(--color-ink-soft)]">or</span>
									<div class="h-px flex-1 bg-[var(--color-card-border)]"></div>
								</div>
								{noOutsideScripts() ? (
									<button type="button" id={`${pre}google-signin-button`} data-testid="google-signin-button" onClick$={handleGoogleRedirect} disabled={loading.value} class={PROVIDER_BUTTON}>
										Continue with Google
									</button>
								) : (
									<div id={`${pre}google-signin-button`} data-testid="google-signin-button" class="flex justify-center items-start box-border h-[44px] py-[2px] overflow-clip [overflow-clip-margin:4px]"></div>
								)}
								{googleUnavailable.value && (
									<p class="text-xs text-[var(--color-ink-soft)] text-center" role="status" data-testid="google-signin-unavailable">
										Google sign-in is unavailable right now.{' '}
										<button type="button" class="underline cursor-pointer" onClick$={() => googleAttempt.value++}>
											Try again
										</button>
									</p>
								)}
							</>
						)}
						{((props.methods.passkeys && !passkeyUnsupported.value) || props.methods.apple) && (
							<>
								{!props.methods.google && (
									<div class={`flex items-center gap-3 ${props.methods.apple ? '' : '[.sr-no-webauthn_&]:hidden'}`}>
										<div class="h-px flex-1 bg-[var(--color-card-border)]"></div>
										<span class="text-xs text-[var(--color-ink-soft)]">or</span>
										<div class="h-px flex-1 bg-[var(--color-card-border)]"></div>
									</div>
								)}
								{props.methods.passkeys && !passkeyUnsupported.value && (
									<button type="button" onClick$={handlePasskey} disabled={loading.value} data-testid="passkey-signin-button" class={`${PROVIDER_BUTTON} [.sr-no-webauthn_&]:hidden`}>
										Sign in with a passkey
									</button>
								)}
								{props.methods.apple && (
									<>
										<button type="button" onClick$={handleApple} disabled={loading.value} id={`${pre}apple-signin-button`} data-testid={`${pre}apple-signin-button`} class={APPLE_BUTTON}>
											Sign in with Apple
										</button>
										{appleUnavailable.value && (
											<p class="text-xs text-[var(--color-ink-soft)] text-center" role="status" data-testid="apple-signin-unavailable">
												Apple sign-in is unavailable right now. Please try again.
											</p>
										)}
									</>
								)}
							</>
						)}
						<div class="text-center text-sm text-[var(--color-ink-soft)] space-y-2 pt-2">
							<p>
								<button
									key={`password-reset-${loading.value}`}
									type="button"
									onClick$={handleForgotPassword}
									disabled={loading.value}
									class="text-[var(--color-ink-soft)] hover:text-[var(--color-ink)] underline cursor-pointer"
								>
									Forgot your {PASSWORD_LABEL.toLowerCase()}? Reset it
								</button>
							</p>
							{/* #401: the links wait for the security check; say so instead of a silent aria-disabled. */}
							{TURNSTILE_SITE_KEY && emailReady && !tokenOk && <p class="text-xs" role="status">{TOKEN_MISSING_HINT}</p>}
							{magicLinkEnabled && (
								<p>
									<button
										key={`magic-link-${loading.value}`}
										type="button"
										onClick$={handleMagicLink}
										disabled={loading.value}
										data-testid="magic-link-request"
										class="text-[var(--color-ink-soft)] hover:text-[var(--color-ink)] underline cursor-pointer"
									>
										Email me a sign-in link
									</button>
								</p>
							)}
							<p>
								New here?{' '}
								<button type="button" onClick$={() => goToView('signup')} class="text-[var(--color-accent)] hover:text-[var(--color-ink)] underline cursor-pointer">
									Create an account
								</button>
							</p>
						</div>
					</div>
				)}

				{view.value === 'signup' && (
					<div class="mt-5 space-y-3">
						<button
							key={`signup-submit-${loading.value}`}
							onClick$={handleSignUp}
							disabled={loading.value}
							aria-disabled={(signupReady && tokenOk) ? 'false' : 'true'}
							class={PRIMARY}
						>
							{loading.value ? 'Creating account...' : 'Create account'}
						</button>
						{primaryHint && <p class="text-xs text-[var(--color-ink-soft)] text-center">{primaryHint}</p>}
						<p class="text-center text-sm text-[var(--color-ink-soft)]">
							Already have an account?{' '}
							<button type="button" onClick$={() => goToView('signin')} class="text-[var(--color-accent)] hover:text-[var(--color-ink)] underline cursor-pointer">
								Sign in
							</button>
						</p>
					</div>
				)}

				{view.value === 'setup' && (
					<div class="mt-5 space-y-3 text-center" data-testid="set-password">
						<h2 class="font-heading text-lg font-medium text-[var(--color-ink)]">Set your password</h2>
						<p class="text-sm text-[var(--color-ink-soft)]">
							The account for <span class="font-medium">{email.value}</span> doesn't have a password yet. We'll email you a link to set one.
						</p>
						<button key={`set-password-${loading.value}`} type="button" onClick$={handleSetPassword} disabled={loading.value} aria-disabled={tokenOk ? 'false' : 'true'} data-testid="set-password-send" class={PRIMARY}>
							{loading.value ? 'Sending...' : 'Email me a link'}
						</button>
						{hint(true) && <p class="text-xs text-[var(--color-ink-soft)]">{hint(true)}</p>}
						<button type="button" onClick$={() => goToView('signin')} class="text-sm text-[var(--color-ink-soft)] hover:text-[var(--color-ink)] underline cursor-pointer">
							Use a different email
						</button>
					</div>
				)}

				{/* ── Registration success ── */}
				{view.value === 'success' && (
					<div class="text-center py-4">
						<div class="mx-auto flex items-center justify-center h-12 w-12 rounded-full bg-[var(--color-parchment)] mb-4">
							<svg class="h-6 w-6 text-[var(--color-accent)]" fill="none" viewBox="0 0 24 24" stroke="currentColor">
								<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M5 13l4 4L19 7" />
							</svg>
						</div>
						<h2 class="font-heading text-lg font-medium text-[var(--color-ink)] mb-2">Check your email</h2>
						<p class="text-sm text-[var(--color-ink-soft)] mb-6">
							We sent a verification link to <span class="font-medium">{email.value}</span>. Open the link in it, then come back here.
						</p>
						<button key={`confirmed-${loading.value}`} type="button" onClick$={handleSignIn} disabled={loading.value} aria-disabled={signinReady && tokenOk ? 'false' : 'true'} data-testid="email-confirmed" class={`${PRIMARY} mb-3`}>
							{loading.value ? 'Signing in...' : 'I confirmed it, sign me in'}
						</button>
						<p class="mb-3 text-sm text-[var(--color-ink-soft)]" role="status">{resendSent.value ? 'We sent it again. Look in the spam folder too.' : 'Nothing there after a minute?'}</p>
						{!resendSent.value && hint(emailReady) && <p class="text-xs text-[var(--color-ink-soft)] mb-3">{hint(emailReady)}</p>}
						<div class="mb-4 flex flex-wrap justify-center gap-x-6 gap-y-2 text-sm">
							{!resendSent.value && (
								<button type="button" data-testid="signup-resend" onClick$={handleResendVerification} disabled={resendLoading.value} class="min-h-[44px] text-[var(--color-ink-soft)] hover:text-[var(--color-ink)] underline cursor-pointer">
									{resendLoading.value ? 'Sending...' : 'Send it again'}
								</button>
							)}
							<button type="button" data-testid="signup-other-email" onClick$={() => goToView('signup')} class="min-h-[44px] text-[var(--color-ink-soft)] hover:text-[var(--color-ink)] underline cursor-pointer">
								Use another address
							</button>
						</div>
					</div>
				)}

				{/* ── Unverified account tried to sign in ── */}
				{view.value === 'verify-needed' && (
					<div class="text-center py-4">
						<h2 class="font-heading text-lg font-medium text-[var(--color-ink)] mb-2">Verify your email</h2>
						<p class="text-sm text-[var(--color-ink-soft)] mb-6">
							Your password is correct, but <span class="font-medium">{email.value}</span> hasn't been verified yet.
							Check your inbox for the verification link{resendSent.value ? ' — we just sent another one.' : '.'}
						</p>
						<button
							onClick$={handleResendVerification}
							disabled={resendLoading.value || resendSent.value}
							aria-disabled={resendSent.value || !(emailReady && tokenOk) ? 'true' : 'false'}
							class={`${PRIMARY} mb-3`}
						>
							{resendLoading.value ? 'Sending...' : resendSent.value ? 'Verification email sent' : 'Resend verification email'}
						</button>
						{!resendSent.value && hint(emailReady) && <p class="text-xs text-[var(--color-ink-soft)] mb-3">{hint(emailReady)}</p>}
						<button key={`confirmed-${loading.value}`} type="button" onClick$={handleSignIn} disabled={loading.value} aria-disabled={signinReady && tokenOk ? 'false' : 'true'} data-testid="email-confirmed" class={`${PROVIDER_BUTTON} mb-3`}>
							{loading.value ? 'Signing in...' : 'I confirmed it, sign me in'}
						</button>
						<button onClick$={() => goToView('signin')} class="text-sm text-[var(--color-ink-soft)] hover:text-[var(--color-ink)] underline cursor-pointer">
							Back to sign in
						</button>
					</div>
				)}

				{/* ── Sign-in link sent ── */}
				{view.value === 'magic-sent' && (
					<div class="text-center py-4" data-testid="magic-link-sent">
						<h2 class="font-heading text-lg font-medium text-[var(--color-ink)] mb-2">Check your email</h2>
						<p class="text-sm text-[var(--color-ink-soft)] mb-6">
							If an account exists for <span class="font-medium">{email.value}</span>, we've sent a link that signs you in. It works once and expires soon.
						</p>
						<form method="post"
							preventdefault:submit
							onSubmit$={handleMagicCode}
							class="mb-6 text-left"
							data-testid="magic-code-form"
						>
							<label for={`${pre}magic-code`} class="block text-sm font-medium text-[var(--color-ink-soft)]">
								Link not opening here? Enter the code from the email
							</label>
							<input
								id={`${pre}magic-code`}
								name="code"
								type="text"
								inputMode="numeric"
								autoComplete="one-time-code"
								maxLength={12}
								placeholder="123456"
								value={magicCode.value}
								onInput$={(_, el) => (magicCode.value = el.value)}
								class={INPUT}
								data-testid="magic-code-input"
							/>
							{magicCodeError.value && (
								<div class="mt-3" data-testid="magic-code-error">
									<SignInError message={magicCodeError.value} />
								</div>
							)}
							<button
								type="submit"
								disabled={magicCodeBusy.value}
								aria-disabled={/^\d{6}$/.test(magicCode.value.replace(/[\s-]/g, '')) ? 'false' : 'true'}
								class={`${PRIMARY} mt-3`}
								data-testid="magic-code-submit"
							>
								{magicCodeBusy.value ? 'Signing in...' : 'Sign in with code'}
							</button>
						</form>
						<button onClick$={() => goToView('signin')} class="text-sm text-[var(--color-ink-soft)] hover:text-[var(--color-ink)] underline cursor-pointer">
							Back to sign in
						</button>
					</div>
				)}

				{/* ── Password reset sent ── */}
				{view.value === 'reset-sent' && (
					<div class="text-center py-4">
						<h2 class="font-heading text-lg font-medium text-[var(--color-ink)] mb-2">Check your email</h2>
						<p class="text-sm text-[var(--color-ink-soft)] mb-6">
							If an account exists for <span class="font-medium">{email.value}</span>, we've sent instructions to reset your password.
						</p>
						<button onClick$={() => goToView('signin')} class="text-sm text-[var(--color-ink-soft)] hover:text-[var(--color-ink)] underline cursor-pointer">
							Back to sign in
						</button>
					</div>
				)}
				</>
			)}
		</div>
	);
});
