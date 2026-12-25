import { $, component$, useSignal, useStyles$, QRL, useContext, useOnWindow, useVisibleTask$ } from '@qwik.dev/core';
import { login, passwordResetFailureMessage, requestPasswordReset } from '~/providers/shop/account/account';
import { checkEmailStatus } from '~/providers/shop/account/check-email';
import { getMe } from '~/services/customer';
import { APP_STATE } from '~/constants';
import { ActiveCustomer } from '~/types';
import { LocalAddressService } from '~/services/LocalAddressService';
import { clearCustomerCacheAfterMutation } from '~/services/customer';
import { registerCustomerFromSignup } from './signup-flow';
import { AuthError } from './AuthError';

const TURNSTILE_SITE_KEY = import.meta.env.VITE_TURNSTILE_SITE_KEY || '';

export interface LoginModalProps {
  isOpen: boolean;
  onClose$: QRL<() => void>;
  onLoginSuccess$?: QRL<() => void>;
}

type Step = 'email' | 'signin' | 'signup' | 'setup' | 'success' | 'reset-sent';

export default component$<LoginModalProps>(({
  isOpen,
  onClose$,
  onLoginSuccess$
}) => {
  useStyles$(`body.login-modal-open { overflow: hidden !important; }`);
  const appState = useContext(APP_STATE);

  const step = useSignal<Step>('email'), email = useSignal(''), password = useSignal(''), confirmPassword = useSignal('');
  const firstName = useSignal(''), lastName = useSignal('');
  const rememberMe = useSignal(true), error = useSignal(''), loading = useSignal(false);
  const turnstileToken = useSignal(''), honeypot = useSignal('');
  const widgetId = useSignal<string>();
  const resetChallenge = $(() => {
    turnstileToken.value = '';
    if (widgetId.value) (window as any).turnstile?.reset(widgetId.value);
  });

  useVisibleTask$(({ track, cleanup }) => {
    track(() => isOpen);
    if (!isOpen || !TURNSTILE_SITE_KEY) return;
    let attempts = 0;
    let timer: ReturnType<typeof setTimeout>;
    const mount = () => {
      const container = document.getElementById('modal-turnstile');
      if (container && (window as any).turnstile) {
        widgetId.value = (window as any).turnstile.render(container, {
          sitekey: TURNSTILE_SITE_KEY,
          theme: 'light',
          callback: (token: string) => { turnstileToken.value = token; },
          'expired-callback': () => { turnstileToken.value = ''; },
        });
      } else if (++attempts < 300) {
        timer = setTimeout(mount, 100);
      }
    };
    if (!document.querySelector('script[src*="challenges.cloudflare.com/turnstile"]')) {
      const script = document.createElement('script');
      script.src = 'https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit';
      script.async = true;
      document.head.appendChild(script);
    }
    mount();
    cleanup(() => {
      clearTimeout(timer);
      if (widgetId.value) (window as any).turnstile?.remove(widgetId.value);
      widgetId.value = undefined;
      turnstileToken.value = '';
    });
  });

  const emailRegex = /^[^\s@]+@[^\s@]+\.[^\s@]+$/;

  const resetAndClose = $(() => {
    email.value = '';
    password.value = '';
    confirmPassword.value = '';
    firstName.value = '';
    lastName.value = '';
    error.value = '';
    step.value = 'email';
  });

  // Below resetAndClose: a handler captures its variables where it stands, and one that is not defined yet throws (Qwik rc.6).
  useOnWindow('keydown', $(async (event: Event) => {
    if (!isOpen) return;
    if ((event as KeyboardEvent).key === 'Escape') {
      resetAndClose();
      await onClose$();
    }
  }));

  const handleEmailContinue = $(async () => {
    error.value = '';
    const trimmed = email.value.trim();
    if (!trimmed) { error.value = 'Please enter your email address.'; return; }
    if (!emailRegex.test(trimmed)) { error.value = 'Please enter a valid email address.'; return; }
    if (TURNSTILE_SITE_KEY && !turnstileToken.value) { error.value = 'Please complete the security check.'; return; }
    loading.value = true;
    const status = await checkEmailStatus(trimmed, turnstileToken.value, honeypot.value);
    await resetChallenge();
    loading.value = false;
    // An imported account without a password gets the set-password path: a password prompt could never succeed.
    step.value = status.exists ? (status.needsPasswordSetup ? 'setup' : 'signin') : 'signup';
  });

  const handleSignIn = $(async () => {
    error.value = '';
    if (TURNSTILE_SITE_KEY && !turnstileToken.value) { error.value = 'Please complete the security check.'; return; }
    if (!password.value.trim()) { error.value = 'Please enter your password.'; return; }
    loading.value = true;
    try {
      const result = await login(email.value.trim(), password.value, {
        turnstileToken: turnstileToken.value,
        rememberMe: rememberMe.value,
      });
      if (result.ok) {
        try {
          const customerData = await getMe();
          if (customerData) {
            appState.customer = {
              title: '',
              firstName: customerData.firstName ?? '',
              id: customerData.id,
              lastName: customerData.lastName ?? '',
              emailAddress: customerData.email,
              phoneNumber: customerData.phone ?? '',
            } as ActiveCustomer;
            try {
              clearCustomerCacheAfterMutation();
              await LocalAddressService.syncFromServer(customerData.id);
              const addresses = LocalAddressService.getAddresses();
              // appState.addressBook / appState.shippingAddress use the
              // checkout area's own long-standing field names — map the
              // native LocalAddress shape onto them at this boundary.
              appState.addressBook = addresses.map((a) => ({
                id: a.id,
                fullName: a.fullName,
                streetLine1: a.line1,
                streetLine2: a.line2 || '',
                company: a.company || '',
                city: a.city,
                province: a.province,
                postalCode: a.postalCode,
                countryCode: a.country,
                phoneNumber: a.phone || '',
                defaultShippingAddress: a.isDefaultShipping,
                defaultBillingAddress: a.isDefaultBilling,
              }));
              if (addresses.length > 0 && !appState.shippingAddress.streetLine1) {
                const defaultShipping = addresses.find(a => a.isDefaultShipping) || addresses[0];
                if (defaultShipping) {
                  appState.shippingAddress = {
                    id: defaultShipping.id,
                    fullName: defaultShipping.fullName,
                    streetLine1: defaultShipping.line1,
                    streetLine2: defaultShipping.line2 || '',
                    city: defaultShipping.city,
                    province: defaultShipping.province,
                    postalCode: defaultShipping.postalCode,
                    countryCode: defaultShipping.country,
                    phoneNumber: defaultShipping.phone || '',
                    company: defaultShipping.company || '',
                  };
                }
              }
            } catch (addrErr) {
              console.warn('[LoginModal] Address sync after login failed:', addrErr);
            }
          }
        } catch (e) {
          console.error('Failed to update customer data:', e);
        }
        if (typeof sessionStorage !== 'undefined') {
          sessionStorage.removeItem('guestCheckoutData');
        }
        resetAndClose();
        await onClose$();
        if (onLoginSuccess$) await onLoginSuccess$();
      } else if (result.code === 'not_verified') {
        error.value = 'Please verify your email address first. Check your inbox for a verification link.';
      } else {
        error.value = result.message;
      }
    } catch {
      error.value = 'An error occurred. Please try again.';
    }
    await resetChallenge();
    loading.value = false;
  });

  const handleSignUp = $(async () => {
    error.value = '';
    if (TURNSTILE_SITE_KEY && !turnstileToken.value) { error.value = 'Please complete the security check.'; return; }
    loading.value = true;
    const result = await registerCustomerFromSignup({
      email: email.value,
      password: password.value,
      confirmPassword: confirmPassword.value,
      firstName: firstName.value,
      lastName: lastName.value,
      errorMessage: 'An error occurred. Please try again.',
      turnstileToken: turnstileToken.value,
    });
    await resetChallenge();
    if (result.step) step.value = result.step;
    if (result.error) error.value = result.error;
    loading.value = false;
  });

  const handleForgotPassword = $(async () => {
    error.value = '';
    if (!email.value.trim()) { error.value = 'Please enter your email address.'; return; }
    if (TURNSTILE_SITE_KEY && !turnstileToken.value) { error.value = 'Please complete the security check.'; return; }
    loading.value = true;
    // Same as the previous platform (O/components/auth/LoginModal.tsx:207-225): send the Turnstile token, and show the real
    // outcome. The API answers 200 whether or not an account exists, so only a 200 is shown as sent.
    const result = await requestPasswordReset(email.value.trim(), turnstileToken.value || undefined);
    await resetChallenge();
    if (result.ok) step.value = 'reset-sent';
    else error.value = passwordResetFailureMessage(result);
    loading.value = false;
  });

  const handleBack = $(() => {
    error.value = '';
    password.value = '';
    confirmPassword.value = '';
    firstName.value = '';
    lastName.value = '';
    step.value = 'email';
  });

  if (!isOpen) return null;

  return (
    <div
      style={{ position: 'fixed', top: 0, left: 0, right: 0, bottom: 0, zIndex: 9999, display: 'flex', alignItems: 'center', justifyContent: 'center', background: 'rgba(0,0,0,0.8)' }}
      onClick$={$(async (e: MouseEvent) => {
        if (e.target === e.currentTarget) {
          resetAndClose();
          await onClose$();
        }
      })}
    >
      <div class="relative w-full max-w-md mx-4">
        <div class="bg-[#FDFAF6] rounded-[3px] border border-[#D8D1C7] shadow-none overflow-hidden">
          <div class="px-6 py-6">

            <div id="modal-turnstile" class={['email', 'signin', 'signup', 'setup'].includes(step.value) ? 'flex justify-center mb-4' : 'hidden'}></div>
            {step.value === 'email' && (
              <div class="space-y-4 font-body">
                <div class="text-center mb-2">
                  <h2 class="text-xl font-bold text-gray-900">Welcome</h2>
                  <p class="mt-1 text-sm text-gray-600">Enter your email to continue</p>
                </div>
                <input
                  type="text" name="website" autoComplete="off" tabIndex={-1} aria-hidden="true"
                  class="!absolute !-left-[9999px] !top-0 !h-0 !w-0 !overflow-hidden"
                  value={honeypot.value}
                  onInput$={(_, el) => (honeypot.value = el.value)}
                />
                <input
                  type="email" id="login-modal-email" autoComplete="email" autoFocus
                  value={email.value}
                  onInput$={(_, el) => (email.value = el.value)}
                  onKeyUp$={(ev) => { if (ev.key === 'Enter') handleEmailContinue(); }}
                  aria-invalid={!!error.value}
                  aria-describedby={error.value ? 'login-modal-error' : undefined}
                  class="appearance-none block w-full px-4 py-3 border border-[#D8D1C7] rounded-[3px] placeholder-gray-400 focus:outline-hidden focus:ring-0 focus:border-[#141210] sm:text-base bg-white"
                  placeholder="you@example.com"
                />
                {error.value && (
                  <AuthError id="login-modal-error" message={error.value} />
                )}
                <button
                  key={`email-continue-${loading.value}`} onClick$={handleEmailContinue} disabled={loading.value}
                  class="w-full flex justify-center py-3 px-4 border border-transparent rounded-[3px] text-sm font-medium text-[#FDFAF6] bg-[#141210] hover:opacity-90 transition-colors cursor-pointer disabled:opacity-50"
                >
                  {loading.value ? 'Checking...' : 'Continue'}
                </button>
                <div class="text-center">
                  <button type="button" onClick$={$(async () => { resetAndClose(); await onClose$(); })}
                    class="text-sm text-gray-500 hover:text-gray-700 cursor-pointer">Close</button>
                </div>
              </div>
            )}

            {step.value === 'signin' && (
              <div class="space-y-4 font-body">
                <div class="text-center mb-2">
                  <h2 class="text-xl font-bold text-gray-900">Welcome back</h2>
                  <p class="mt-1 text-sm text-gray-600">{email.value}</p>
                  <button onClick$={handleBack} class="text-xs text-gray-500 hover:text-gray-700 underline mt-1 cursor-pointer">
                    Use a different email
                  </button>
                </div>
                <input
                  type="password" autoComplete="current-password" autoFocus
                  value={password.value}
                  onInput$={(_, el) => (password.value = el.value)}
                  onKeyUp$={(ev) => { if (ev.key === 'Enter') handleSignIn(); }}
                  class="appearance-none block w-full px-4 py-3 border border-[#D8D1C7] rounded-[3px] placeholder-gray-400 focus:outline-hidden focus:ring-0 focus:border-[#141210] sm:text-base bg-white"
                  placeholder="Enter your password"
                />
                <div class="flex items-center justify-between">
                  <label class="flex items-center gap-2 text-sm text-gray-700 cursor-pointer">
                    <input type="checkbox" checked onChange$={(_, el) => (rememberMe.value = el.checked)}
                      class="h-4 w-4 text-[var(--color-accent)] focus:ring-[var(--color-accent)] border-gray-300 rounded-sm" />
                    Remember me
                  </label>
                  <button key={`password-reset-${loading.value}`} onClick$={handleForgotPassword} disabled={loading.value}
                    class="text-sm text-gray-600 hover:text-gray-800 cursor-pointer underline">
                    Forgot password?
                  </button>
                </div>
                {error.value && (
                  <AuthError message={error.value} />
                )}
                <button key={`signin-submit-${loading.value}`} onClick$={handleSignIn} disabled={loading.value}
                  class="w-full flex justify-center py-3 px-4 border border-transparent rounded-[3px] text-sm font-medium text-[#FDFAF6] bg-[#141210] hover:opacity-90 transition-colors cursor-pointer disabled:opacity-50">
                  {loading.value ? 'Signing in...' : 'Sign In'}
                </button>
                <div class="text-center">
                  <button type="button" onClick$={$(async () => { resetAndClose(); await onClose$(); })}
                    class="text-sm text-gray-500 hover:text-gray-700 cursor-pointer">Close</button>
                </div>
              </div>
            )}

            {step.value === 'setup' && (
              <div class="space-y-4 font-body">
                <div class="text-center mb-2">
                  <h2 class="text-xl font-bold text-gray-900">Set your password</h2>
                  <p class="mt-1 text-sm text-gray-600">{email.value}</p>
                  <button onClick$={handleBack} class="text-xs text-gray-500 hover:text-gray-700 underline mt-1 cursor-pointer">
                    Use a different email
                  </button>
                </div>
                <p class="text-sm text-gray-600 text-center">
                  Your account doesn't have a password yet. We'll email you a link to set one.
                </p>
                {error.value && (
                  <AuthError message={error.value} />
                )}
                <button key={`setup-submit-${loading.value}`} onClick$={handleForgotPassword} disabled={loading.value}
                  class="w-full flex justify-center py-3 px-4 border border-transparent rounded-[3px] text-sm font-medium text-[#FDFAF6] bg-[#141210] hover:opacity-90 transition-colors cursor-pointer disabled:opacity-50">
                  {loading.value ? 'Sending...' : 'Email me a link'}
                </button>
                <div class="text-center">
                  <button type="button" onClick$={$(async () => { resetAndClose(); await onClose$(); })}
                    class="text-sm text-gray-500 hover:text-gray-700 cursor-pointer">Close</button>
                </div>
              </div>
            )}

            {step.value === 'signup' && (
              <div class="space-y-4 font-body">
                <div class="text-center mb-2">
                  <h2 class="text-xl font-bold text-gray-900">Create your account</h2>
                  <p class="mt-1 text-sm text-gray-600">{email.value}</p>
                  <button onClick$={handleBack} class="text-xs text-gray-500 hover:text-gray-700 underline mt-1 cursor-pointer">
                    Use a different email
                  </button>
                </div>
                <div class="grid grid-cols-2 gap-4">
                  <input type="text" autoComplete="given-name" autoFocus
                    value={firstName.value} onInput$={(_, el) => (firstName.value = el.value)}
                    class="appearance-none block w-full px-3 py-2 border border-[#D8D1C7] rounded-[3px] placeholder-gray-400 focus:outline-hidden focus:ring-0 focus:border-[#141210] sm:text-sm bg-white"
                    placeholder="First name" />
                  <input type="text" autoComplete="family-name"
                    value={lastName.value} onInput$={(_, el) => (lastName.value = el.value)}
                    class="appearance-none block w-full px-3 py-2 border border-[#D8D1C7] rounded-[3px] placeholder-gray-400 focus:outline-hidden focus:ring-0 focus:border-[#141210] sm:text-sm bg-white"
                    placeholder="Last name" />
                </div>
                <input type="password" autoComplete="new-password"
                  value={password.value} onInput$={(_, el) => (password.value = el.value)}
                  class="appearance-none block w-full px-4 py-3 border border-[#D8D1C7] rounded-[3px] placeholder-gray-400 focus:outline-hidden focus:ring-0 focus:border-[#141210] sm:text-base bg-white"
                  placeholder="Create a password" />
                <input type="password" autoComplete="new-password"
                  value={confirmPassword.value} onInput$={(_, el) => (confirmPassword.value = el.value)}
                  onKeyUp$={(ev) => { if (ev.key === 'Enter') handleSignUp(); }}
                  class="appearance-none block w-full px-4 py-3 border border-[#D8D1C7] rounded-[3px] placeholder-gray-400 focus:outline-hidden focus:ring-0 focus:border-[#141210] sm:text-base bg-white"
                  placeholder="Confirm password" />
                {error.value && (
                  <AuthError message={error.value} />
                )}
                <button key={`signup-submit-${loading.value}`} onClick$={handleSignUp} disabled={loading.value}
                  class="w-full flex justify-center py-3 px-4 border border-transparent rounded-[3px] text-sm font-medium text-[#FDFAF6] bg-[#141210] hover:opacity-90 transition-colors cursor-pointer disabled:opacity-50">
                  {loading.value ? 'Creating account...' : 'Create Account'}
                </button>
                <div class="text-center">
                  <button type="button" onClick$={$(async () => { resetAndClose(); await onClose$(); })}
                    class="text-sm text-gray-500 hover:text-gray-700 cursor-pointer">Close</button>
                </div>
              </div>
            )}

            {step.value === 'success' && (
              <div class="text-center py-4">
                <div class="bg-[var(--color-parchment)] border border-[#D8D1C7] rounded-[3px] p-6">
                  <svg class="w-12 h-12 text-[var(--color-accent)] mx-auto mb-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                    <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M5 13l4 4L19 7" />
                  </svg>
                  <h3 class="text-lg font-semibold text-[var(--color-ink)] mb-2">Check your email</h3>
                  <p class="text-gray-600 mb-4">
                    We sent a verification link to <span class="font-medium">{email.value}</span>. Click the link to activate your account.
                  </p>
                  <button onClick$={handleBack}
                    class="text-sm font-medium text-[var(--color-accent)] hover:text-[var(--color-ink)] cursor-pointer">
                    Back to sign in →
                  </button>
                </div>
              </div>
            )}

            {step.value === 'reset-sent' && (
              <div class="text-center py-4">
                <div class="bg-[var(--color-parchment)] border border-[#D8D1C7] rounded-[3px] p-6">
                  <svg class="w-12 h-12 text-[var(--color-accent)] mx-auto mb-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                    <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M3 8l7.89 5.26a2 2 0 002.22 0L21 8M5 19h14a2 2 0 002-2V7a2 2 0 00-2-2H5a2 2 0 00-2 2v10a2 2 0 002 2z" />
                  </svg>
                  <h3 class="text-lg font-semibold text-[var(--color-ink)] mb-2">Check your email</h3>
                  <p class="text-gray-600 mb-4">
                    If an account exists for <span class="font-medium">{email.value}</span>, we've sent instructions to reset your password.
                  </p>
                  <button onClick$={$(async () => { resetAndClose(); await onClose$(); })}
                    class="text-sm font-medium text-[var(--color-accent)] hover:text-[var(--color-ink)] cursor-pointer">
                    Close
                  </button>
                </div>
              </div>
            )}
          </div>
        </div>
      </div>
    </div>
  );
});
