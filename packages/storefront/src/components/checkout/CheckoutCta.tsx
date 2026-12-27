import { $, component$, useOnDocument, useOnWindow, useSignal, useTask$, type QRL, type Signal } from '@qwik.dev/core';
import { isBrowser } from '@qwik.dev/core/build';
import { Link } from '@qwik.dev/router';
import { policySentence } from '~/theme/theme.config';
import { checkoutCtaLabel } from './cta-label';
import { barYields } from './cta-yield';
import { useStoreIdentityLoader } from '~/routes/layout';

interface CheckoutCtaProps {
  checkoutState: any;
  checkoutValidation: any;
  formattedTotal: Signal<string | null>;
  isOrderProcessing: Signal<boolean>;
  onPlaceOrder$: QRL<() => void>;
  state: { loading: boolean };
}

export const CheckoutDesktopCta = component$<CheckoutCtaProps>((props) => {
  const identity = useStoreIdentityLoader().value.identity;
  return (
  <>
    <div class={`checkout-cta-inline ${!props.checkoutValidation.isAllValid ? 'checkout-cta-inline-invalid' : ''}`}>
      <button
        onClick$={$(() => {
          if (props.state.loading || props.checkoutState.isLoading) return;
          props.onPlaceOrder$();
        })}
        disabled={props.isOrderProcessing.value}
        aria-disabled={props.checkoutValidation.isAllValid ? 'false' : 'true'}
        class={`checkout-cta btn-ready ${!props.checkoutValidation.isAllValid ? 'checkout-cta-invalid' : ''}`}
      >
        {props.state.loading || props.checkoutState.isLoading ? (
          <span class="flex items-center justify-center">
            <svg class="animate-spin -ml-1 mr-3 h-5 w-5 text-white" xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24">
              <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4"></circle>
              <path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"></path>
            </svg>
            Processing...
          </span>
        ) : (
          <span class="checkout-cta-label flex items-center justify-center">
            {props.formattedTotal.value
              ? `${checkoutCtaLabel(props.formattedTotal.value)} \u2014 ${props.formattedTotal.value}`
              : checkoutCtaLabel(null)}
          </span>
        )}
        {!props.checkoutValidation.isAllValid && (
          <span class="checkout-cta-stop-icon" aria-hidden="true">
            <svg class="w-3.5 h-3.5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <circle cx="12" cy="12" r="9" stroke-width="2"></circle>
              <path stroke-linecap="round" stroke-width="2" d="M8.5 8.5l7 7M15.5 8.5l-7 7"></path>
            </svg>
          </span>
        )}
      </button>
      {!props.checkoutValidation.isAllValid && (
        <div class="checkout-cta-tooltip">
          Please complete all required fields to continue
        </div>
      )}
    </div>
    <div class="checkout-below-cta" style="margin-top:20px;">
      <p class="text-[11px] text-center leading-relaxed" style="color: rgba(28,25,23,0.45)">
        By completing your purchase you agree to our{' '}
        <Link href="/terms/" target="_blank" class="underline" style="color: rgba(28,25,23,0.65)">Terms & Conditions</Link>
        {' '}and{' '}
        <Link href="/privacy/" target="_blank" class="underline" style="color: rgba(28,25,23,0.65)">Privacy Policy</Link>.
      </p>
      <div class="flex items-center justify-center gap-2 text-[12px] text-[rgba(100,85,65,0.72)] mt-2">
        <svg class="w-4 h-4 text-[rgba(100,85,65,0.7)]" fill="none" stroke="currentColor" viewBox="0 0 24 24">
          <path stroke-linecap="round" stroke-linejoin="round" stroke-width="1.8" d="M12 11c1.1 0 2-.9 2-2V7a2 2 0 00-4 0v2c0 1.1.9 2 2 2zm6 0h-1V9a5 5 0 10-10 0v2H6a2 2 0 00-2 2v5a2 2 0 002 2h12a2 2 0 002-2v-5a2 2 0 00-2-2z" />
        </svg>
        <span>{policySentence(identity.policies.payment)} · {policySentence(identity.policies.shipping)} · {policySentence(identity.policies.returns)}</span>
      </div>
    </div>
  </>
  );
});

export const CheckoutMobileCta = component$<CheckoutCtaProps>((props) => {
  // The fixed bar never covers the express pay buttons (#532): while their row is shown and on screen the bar steps aside, as
  // the product page's bar does for its purchase controls; it returns once the row scrolls away. Layout only, no data.
  const yielding = useSignal(false);
  const measure = $(() => {
    const read = () => {
      const row = document.querySelector<HTMLElement>('.checkout-express');
      yielding.value = barYields(row?.getBoundingClientRect() ?? null, row?.getAttribute('aria-hidden') !== 'true', window.innerHeight);
      return row as (HTMLElement & { srBarWatch?: MutationObserver }) | null;
    };
    // The row shows itself when the wallet buttons have painted (aria-hidden flips, its height does not change): read again then.
    const row = read();
    if (row && !row.srBarWatch) {
      row.srBarWatch = new MutationObserver(read);
      row.srBarWatch.observe(row, { attributes: true, attributeFilter: ['aria-hidden'] });
    }
  });
  useOnWindow('scroll', measure);
  useOnWindow('resize', measure);
  // The first measure on browser idle (a document event, not an eager visible task); on a client-side entry, after the render.
  useOnDocument('qidle', measure);
  useTask$(() => { if (isBrowser) requestAnimationFrame(() => { void measure(); }); });
  return (
  <div class={`sticky-cta-bar${yielding.value ? ' is-yielding' : ''}`} aria-hidden={yielding.value ? 'true' : undefined} inert={yielding.value || undefined}>
    <div class="sticky-cta-total">
      <div class="sticky-cta-total-label">Total</div>
      <div class="sticky-cta-total-amount">
        {props.formattedTotal.value ?? '\u2014'}
      </div>
    </div>
    <button
      onClick$={$(() => {
        if (props.state.loading || props.checkoutState.isLoading) return;
        props.onPlaceOrder$();
      })}
      disabled={props.isOrderProcessing.value}
      aria-disabled={props.checkoutValidation.isAllValid ? 'false' : 'true'}
      class="sticky-cta-btn btn-ready"
    >
      {props.state.loading || props.checkoutState.isLoading ? (
        <span class="flex items-center justify-center gap-2">
          <svg class="animate-spin h-4 w-4 text-white" xmlns="http://www.w3.org/2000/svg" fill="none" viewBox="0 0 24 24">
            <circle class="opacity-25" cx="12" cy="12" r="10" stroke="currentColor" stroke-width="4"></circle>
            <path class="opacity-75" fill="currentColor" d="M4 12a8 8 0 018-8V0C5.373 0 0 5.373 0 12h4zm2 5.291A7.962 7.962 0 014 12H0c0 3.042 1.135 5.824 3 7.938l3-2.647z"></path>
          </svg>
          Processing...
        </span>
      ) : (
        checkoutCtaLabel(props.formattedTotal.value)
      )}
    </button>
  </div>
  );
});
