import type { StripePaymentElementOptions } from '@stripe/stripe-js';
import { $, component$, useSignal, useVisibleTask$, type QRL, type ReadonlySignal, type Signal } from '@qwik.dev/core';
import { useStoreIdentityLoader } from '~/routes/layout';
import { OrderProcessingModal, platformAction } from '~/platform/gateway';
import { CheckoutEmptyCart } from './CheckoutEmptyCart';
import { CheckoutMobileCta } from './CheckoutCta';
import { CheckoutOrderSummary } from './CheckoutOrderSummary';
import { CheckoutPaymentPanel } from './CheckoutPaymentPanel';
import { CheckoutPaymentMessaging } from './CheckoutPaymentMessaging';
import type { PaymentMessagingOptions } from './payment-messaging';
import { firstPlaces } from './payment-messaging';
import { ExpressCheckout } from './ExpressCheckout';
import type { ExpressCheckoutOptions, ExpressOrderForm, ExpressOrderResult } from './express-checkout';
import { CheckoutResumePanel } from './CheckoutResumePanel';
import type { PaymentInitState } from './PaymentInitRetry';
import type { PayableOrder } from './payable-order';
import type { ShopConfig } from '~/sellright/types/checkout';
import { showsEmptyCart, type ServerCartValue, type StoreFacts } from '~/routes/checkout/summary-cart';
import type { CheckoutPhase, PaymentMethod, ResumeView } from '~/hooks/useCheckout';
import type { LoyaltyViewData } from '~/platform/controllers/loyalty';
import type { ActionResult } from '~/platform/views';
import { holdPlace } from '~/utils/glide';

interface CheckoutPageViewProps {
  checkoutState: any;
  checkoutValidation: any;
  formattedTotal: Signal<string | null>;
  /** Pay-over-time messaging shown at the top of checkout; null hides it. */
  paymentMessaging: ReadonlySignal<PaymentMessagingOptions | null>;
  /** Apple Pay / Google Pay at the top of checkout; null hides it. */
  expressCheckout: ReadonlySignal<ExpressCheckoutOptions | null>;
  expressCountry: string;
  expressRedeemPoints: number;
  onExpressPlaceOrder$: QRL<(form: ExpressOrderForm, expectedAmount: number) => Promise<ExpressOrderResult>>;
  onExpressError$: QRL<(message: string) => void>;
  gatewayConfirmTrigger: Signal<number>;
  totalConfirmed: Signal<boolean>;
  hasMixedPreOrder: { value: boolean };
  shopConfig: Signal<ShopConfig | null>;
  isCartEmpty: Signal<boolean>;
  isOrderProcessing: Signal<boolean>;
  localCart: any;
  onGatewaySuccess$: QRL<() => void>;
  /** A card payment the shop cannot resolve yet. */
  onGatewayUnresolved$: QRL<(attemptId: string, mountGen?: number) => void>;
  /** Take the placed, unpaid order back so that its address or email can be changed. */
  onChangeDetails$: QRL<() => void>;
  onPaymentError$: QRL<(message: string, mountGen?: number) => void>;
  onPaymentFieldError$: QRL<(message: string, mountGen?: number) => void>;
  onPaymentInitError$: QRL<(message: string, mountGen?: number) => void>;
  onPaymentProcessingChange$: QRL<(processing: boolean, mountGen?: number) => void>;
  onPlaceOrder$: QRL<() => void>;
  onResumeMethod$: QRL<(method: PaymentMethod) => void>;
  onResumeRetry$: QRL<() => void>;
  onStartNewCart$: QRL<() => void>;
  pageLoading: Signal<boolean>;
  /** The store's card gateway is Stripe, as the server knew it when it made the page (useCheckoutStripeStore); null: not known. */
  storeFacts: StoreFacts;
  /** The document request carried no cart cookie (useCheckoutNoCartCookie): the empty view paints from SSR; the entry read still decides. */
  noCartCookie?: boolean;
  /** L11: the route loader's display-only server read of the cart (null = none), or the ADR-0001 shell marker; see routes/checkout/summary-cart.ts. */
  serverCart: ReadonlySignal<ServerCartValue>;
  /** L11: the client's checkout-entry live read has landed. */
  entryReadDone: Signal<boolean>;
  paymentInit: PaymentInitState;
  paymentMethod: Signal<PaymentMethod>;
  promoExpanded: Signal<boolean>;
  loyalty: ReadonlySignal<LoyaltyViewData | null>;
  onRedeemToggle$: QRL<(on: boolean) => Promise<ActionResult>>;
  shippingCents: Signal<number | null>;
  showProcessingModal: Signal<boolean>;
  srState: {
    phase: CheckoutPhase;
    code: string;
    receiptToken: string;
    clientSecret: string;
    grandTotal: number;
    shownTotal: number;
    error: string | null;
    resume: ResumeView;
    resumeLines: { name: string; quantity: number }[];
    resumeBilling?: StripePaymentElementOptions['defaultValues'];
    paymentError: string | null;
  };
  state: { loading: boolean; error: string | null };
  stripeConfirmTrigger: Signal<number>;
  stripePublishableKey: Signal<string>;
  /** #372: the order PAY charges (created on the first PAY). */
  ensureOrder$: QRL<() => Promise<PayableOrder | null>>;
  chargeTotalCents: ReadonlySignal<number>;
  currency: string;
}

export const CheckoutPageView = component$<CheckoutPageViewProps>((props) => {
  const identity = useStoreIdentityLoader();
  const lead = useSignal<HTMLElement>();
  const places = firstPlaces({ loading: props.pageLoading.value, stripe: props.storeFacts.stripe, wallets: !!props.expressCheckout.value, currency: identity.value.identity.currency });
  const walletsSettled = useSignal(false);
  const cardFormReady = useSignal(false);
  useVisibleTask$(({ track, cleanup }) => {
    const el = track(() => lead.value);
    if (el) cleanup(holdPlace(el));
  }, { strategy: 'document-ready' });
  return (
  <div class="checkout-layout">
    {props.srState.resume !== 'none' ? (
      // Resuming a converted cart's original order comes BEFORE the empty-cart view and every form/shipping/stock gate:
      // its own minimal payment view, never the new-order panel.
      <CheckoutResumePanel
        gatewayConfirmTrigger={props.gatewayConfirmTrigger}
        onGatewaySuccess$={props.onGatewaySuccess$}
        onGatewayUnresolved$={props.onGatewayUnresolved$}
        onPaymentError$={props.onPaymentError$}
        onPaymentFieldError$={props.onPaymentFieldError$}
        onPaymentInitError$={props.onPaymentInitError$}
        onPaymentProcessingChange$={props.onPaymentProcessingChange$}
        onResumeMethod$={props.onResumeMethod$}
        onResumeRetry$={props.onResumeRetry$}
        onStartNewCart$={props.onStartNewCart$}
        paymentInit={props.paymentInit}
        paymentMethod={props.paymentMethod}
        shopConfig={props.shopConfig}
        srState={props.srState}
        state={props.state}
        stripeConfirmTrigger={props.stripeConfirmTrigger}
        stripePublishableKey={props.stripePublishableKey}
      />
    ) : showsEmptyCart({ isCartEmpty: props.isCartEmpty.value, pageLoading: props.pageLoading.value, noCartCookie: props.noCartCookie }) ? (
      // A refused order (409 / pre-submit read) drops the sold-out line and empties the cart: say why instead of a bare empty state.
      <CheckoutEmptyCart message={props.localCart.notice || props.state.error} />
    ) : (
      <div class="min-h-screen">
        <OrderProcessingModal
          visible={props.showProcessingModal.value}
          storeName={identity.value.identity.storeName}
          onClose$={platformAction('ui.press', $(() => {
            props.showProcessingModal.value = false;
            props.isOrderProcessing.value = false;
          }))}
        />
        <div class="checkout-container max-w-7xl mx-auto pt-5 pb-10 sm:px-6 lg:px-8">
          <div class="checkout-columns lg:flex lg:gap-x-8 xl:gap-x-12">
            <CheckoutOrderSummary
              formattedTotal={props.formattedTotal}
              hasMixedPreOrder={props.hasMixedPreOrder}
              localCart={props.localCart}
              pageLoading={props.pageLoading}
              serverCart={props.serverCart}
              pointsStore={props.storeFacts.points}
              entryReadDone={props.entryReadDone}
              promoExpanded={props.promoExpanded}
              loyalty={props.loyalty}
              onRedeemToggle$={props.onRedeemToggle$}
              shippingCents={props.shippingCents}
            />
            <CheckoutPaymentPanel {...props} walletsSettled={walletsSettled} cardFormReady={cardFormReady}>
              {/* Express row + pay-later messaging: below the order summary, inside the form column's gutter (#338). */}
              <div q:slot="lead" ref={lead}>
                <ExpressCheckout
                  reserve={places.wallets}
                  gateway={props.expressCheckout.value}
                  cartToken={props.expressCheckout.value?.cartToken ?? null}
                  continueHint
                  shareStripe={props.checkoutValidation.isCustomerValid && props.checkoutValidation.isShippingAddressValid}
                  label="Express checkout"
                  country={props.expressCountry}
                  couponCodes={[...(props.localCart.cart.couponCodes ?? [])]}
                  redeemPoints={props.expressRedeemPoints}
                  items={props.localCart.cart.lines.map((l: { sku: string; quantity: number }) => ({ sku: l.sku, quantity: l.quantity }))}
                  cartKey={`${props.localCart.cart.token}:${props.localCart.cart.revision}:${props.localCart.cart.quoteHash ?? ''}`}
                  onPlaceOrder$={props.onExpressPlaceOrder$}
                  onError$={props.onExpressError$}
                  onSettled$={$(() => { walletsSettled.value = true; })}
                />
                <CheckoutPaymentMessaging options={props.paymentMessaging.value} reserve likely={places.line} shareStripe={props.checkoutValidation.isCustomerValid && props.checkoutValidation.isShippingAddressValid} />
              </div>
            </CheckoutPaymentPanel>
          </div>
        </div>
        {/* Once the details are valid the payment panel's own PAY is the action (#372). */}
        {props.srState.phase !== 'paying' && props.srState.phase !== 'placing' && !(props.checkoutValidation.isCustomerValid && props.checkoutValidation.isShippingAddressValid && !props.srState.code && props.chargeTotalCents.value > 0) && <CheckoutMobileCta {...props} />}
      </div>
    )}
  </div>
  );
});
