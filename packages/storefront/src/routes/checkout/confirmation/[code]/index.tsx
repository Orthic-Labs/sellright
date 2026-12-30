import { component$, useContext, useStore, useVisibleTask$ } from '@qwik.dev/core';
import { Link, useLocation } from '@qwik.dev/router';
import { CartContextId, retireSettledCart } from '~/contexts/CartContext';
import { getOrder, verifyGatewayPayment } from '~/providers/shop/checkout/checkout';
import type { OrderSummary, OrderAddressSnapshot } from '~/sellright/types/checkout';
import { formatPrice } from '~/utils';
import { receiptOf } from '~/utils/receipt-link';
import { OptimizedImage } from '~/components/ui/LazyImage';
import { trackPurchaseOnce } from '~/platform/controllers/conversion';
import { TIMELINE, activeStepFromState, parseLineName, isOrderSettled, isOrderTerminalUnpaid, isOrderUnpaid, unpaidOrderView, assetUrl, readOrderUntilSettled, resolveConfirmationEmail, gatewayReturnVerificationError, gatewayReturnProcessing, paymentRefused, paymentUnclear, reverifyUntilSettled, loadFailure, type GatewayVerifyOutcome } from './confirmation-data';
import { PaymentVerificationError } from '~/components/checkout/PaymentVerificationError';
import { PaymentNotCompleted } from '~/components/checkout/PaymentNotCompleted';
import { PaymentProcessing } from '~/components/checkout/PaymentProcessing';
import { APP_STATE } from '~/constants';
import { endTypedAddress } from '~/utils/saved-address';
import { displayOrderCode } from '~/utils/order-code';
import { orderLineLabel } from '~/utils/line-label';
import { paymentText } from '~/utils/payment-text';
import { BACKORDER_ORDER_NOTE, lineBackorderNotice, orderHasBackorder } from '~/utils/backorder';

export { confirmationHead as head } from '~/platform/checkout';

/** The receipt as the page reads it: `OrderSummary` plus the facts #393 adds to GET /v1/shop/orders/{code} (the billing
 *  address, and per payment the card brand + last four — nothing more of the card). Optional so the page also renders
 *  against a client generated before them. */
type ConfirmationOrder = Omit<OrderSummary, 'payments'> & {
	billingAddress?: OrderAddressSnapshot | null;
	payments: Array<OrderSummary['payments'][number] & { cardBrand?: string | null; cardLast4?: string | null }>;
};

const ConfirmationPage = component$(() => {
	const loc = useLocation();
	const { code } = loc.params;
	const localCart = useContext(CartContextId);
	const appState = useContext(APP_STATE);
	const store = useStore<{
		order?: ConfirmationOrder;
		loading: boolean;
		error?: { title: string; text: string };
		/** Set when a hosted-gateway return (Sezzle) could not be verified — shows the "Payment verification error" screen instead of a confirmation. */
		verificationError?: string;
		/** A hosted-gateway return that is approved but not captured yet: 'checking' while the page re-verifies, 'waiting' after. */
		processing?: 'checking' | 'waiting';
		/** The shop does not know yet whether that payment went through. */
		unclear?: boolean;
		/** The order is not paid: its payment was refused, or none has arrived. */
		unpaid?: 'refused' | 'unpaid';
	}>({
		loading: true,
	});

	useVisibleTask$(async ({ cleanup }) => {
		endTypedAddress(appState);
		// Abort in-flight reads and stop polling when the page unmounts —
		// otherwise a shopper who navigates away leaves a loop re-reading the
		// order (and writing state into a dead component) for up to ~12s (see CONFIRMATION_POLL_DELAYS_MS).
		const ac = new AbortController();
		cleanup(() => ac.abort());
		try {
			// Receipt-token scoped read (or authed owner). The token is carried as
			// ?rt= from the placing session + the Stripe return_url.
			const rt = receiptOf(code, loc.url.searchParams);

			// Sezzle's hosted checkout redirects back here with `paymentAttempt`
			// (see engine/internal/payments's completeUrl) —
			// reconcile it before reading the order so its own webhook lag
			// doesn't leave the shopper looking at a stale PendingPayment state
			// any longer than necessary. A failed/late reconcile here isn't
			// fatal — the polling loop below still catches a webhook that lands
			// a moment later.
			const paymentAttempt = loc.url.searchParams.get('paymentAttempt') || undefined;
			let verify: GatewayVerifyOutcome = { kind: 'none' };
			if (paymentAttempt) {
				try {
					const result = await verifyGatewayPayment(code, paymentAttempt, rt, ac.signal);
					verify = { kind: 'verified', status: result.status, message: result.message };
				} catch (error) {
					if (ac.signal.aborted) return;
					verify = { kind: 'threw' };
					console.warn('[Confirmation] gateway verify failed (will still poll the order):', error);
				}
			}

			// Tolerate webhook lag: Stripe redirects here the instant the shopper
			// returns, but the webhook that flips the order to Paid may land a
			// moment later. Poll a few times while still PendingPayment.
			// Nothing lands any more after a refusal, so that is said at once.
			const redirectStatus = paymentAttempt ? null : loc.url.searchParams.get('redirect_status');
			let order = await readOrderUntilSettled((signal) => getOrder(code, rt, signal), ac.signal, redirectStatus === 'failed' ? { attempts: 0 } : {});
			if (!order) return; // aborted — the page is gone, touch nothing
			store.order = order as ConfirmationOrder;

			// DD30367: Sezzle approved the checkout but had not posted the capture yet. Say so, and keep re-verifying until it
			// lands (the background return-verify job covers a shopper who closes the page).
			if (paymentAttempt && gatewayReturnProcessing(true, verify, order.state)) {
				store.processing = 'checking';
				store.unclear = paymentUnclear(verify);
				store.loading = false;
				const later = await reverifyUntilSettled(
					async (signal) => {
						const result = await verifyGatewayPayment(code, paymentAttempt, rt, signal);
						verify = { kind: 'verified', status: result.status, message: result.message };
						store.unclear = paymentUnclear(verify);
						return result;
					},
					(signal) => getOrder(code, rt, signal),
					ac.signal,
				);
				if (!later) return;
				order = later;
				store.order = order as ConfirmationOrder;
				if (paymentRefused(verify, order.state)) {
					store.processing = undefined;
					store.unpaid = 'refused';
					return;
				}
				if (order.state === 'PendingPayment') {
					store.processing = 'waiting';
					return;
				}
				store.processing = undefined;
			}

			// A gateway return that could not be verified (and an order that is not settled) is never shown as a confirmation.
			const verificationError = gatewayReturnVerificationError(!!paymentAttempt, verify, order.state);
			if (verificationError) {
				store.verificationError = verificationError;
				store.loading = false;
				return;
			}

			if (!paymentAttempt) {
				let view = unpaidOrderView(order, redirectStatus);
				if (view === 'processing') {
					store.processing = 'checking';
					store.loading = false;
					const later = await reverifyUntilSettled(async () => {}, (signal) => getOrder(code, rt, signal), ac.signal);
					if (!later) return;
					order = later;
					store.order = order as ConfirmationOrder;
					view = unpaidOrderView(order, order.paymentStatus === 'failed' ? 'failed' : redirectStatus);
					if (view === 'processing') {
						store.processing = 'waiting';
						return;
					}
					store.processing = undefined;
				}
				if (view === 'refused' || view === 'unpaid') {
					store.unpaid = view;
					store.loading = false;
					return;
				}
			}

			if (isOrderSettled(order.state)) {
				// Plan v3.1 §3.5: purchase, once per order code (every settled checkout path lands here). The sessionStorage key holds
				// analytics state only (never stock); GA4 also dedupes by transaction_id = the order code.
				void trackPurchaseOnce(order);
				// Free the cart slot — but only if the cookie's cart is the one that became THIS order: an old
				// confirmation page opened while a newer cart exists must leave that cart alone. The retirement
				// verifies the order server-side under the cart lock and announces the cart-updated event.
				retireSettledCart(localCart, code);
			}

			store.loading = false;
		} catch (error) {
			if (ac.signal.aborted) return;
			console.error('[Confirmation] the order could not be read:', error);
			store.error = loadFailure(error);
			store.loading = false;
		}
	});

	return (
		<div class="bg-[var(--color-parchment)] min-h-screen">

			{/* ── Loading skeleton ── */}
			{store.loading && !store.error && (
				<div class="max-w-3xl mx-auto pt-20 pb-24 px-6">
					<div class="text-center animate-pulse">
						<div class="h-5 w-5 bg-[#E5E0D8] rounded-full mx-auto mb-6" />
						<div class="h-10 bg-[#E5E0D8] rounded w-80 mx-auto mb-3" />
						<div class="h-3 bg-[#E5E0D8] rounded w-48 mx-auto mb-2" />
						<div class="h-3 bg-[#E5E0D8] rounded w-56 mx-auto" />
					</div>
				</div>
			)}

			{/* ── Error state ── */}
			{store.error && (
				<div class="max-w-2xl mx-auto pt-20 pb-24 px-6 text-center">
					<svg class="w-10 h-10 mx-auto text-[var(--color-accent)] mb-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
						<path stroke-linecap="round" stroke-linejoin="round" stroke-width="1.5" d="M12 9v2m0 4h.01m-6.938 4h13.856c1.54 0 2.502-1.667 1.732-2.5L13.732 4c-.77-.833-1.732-.833-2.5 0L4.268 18.5c-.77.833.192 2.5 1.732 2.5z" />
					</svg>
					<h1 class="font-display text-4xl text-[var(--color-ink)] mb-3" style="line-height: 1.1">{store.error.title}</h1>
					<p class="text-[#5b5a56] text-sm mb-8">{store.error.text}</p>
					<Link href="/track-order/" class="mr-8 inline-flex items-center text-xs tracking-[0.14em] uppercase text-[var(--color-ink)] border-b border-[var(--color-ink)] pb-0.5 hover:opacity-70 transition-opacity">
						Find my order
					</Link>
					<Link href="/" class="inline-flex items-center text-xs tracking-[0.14em] uppercase text-[var(--color-ink)] border-b border-[var(--color-ink)] pb-0.5 hover:opacity-70 transition-opacity">
						Return home
					</Link>
				</div>
			)}

			{/* ── Payment processing (approved at the gateway, capture not posted yet) ── */}
			{store.order && !store.error && store.processing && (
				<PaymentProcessing code={code} email={resolveConfirmationEmail(store.order, appState.customer?.emailAddress)} stillChecking={store.processing === 'checking'} unclear={store.unclear} />
			)}

			{/* ── Payment verification error (hosted-gateway return that could not be verified) ── */}
			{store.order && !store.error && !store.processing && store.verificationError && (
				<PaymentVerificationError code={code} message={store.verificationError} />
			)}

			{/* ── Not paid ── */}
			{store.order && !store.error && store.unpaid && <PaymentNotCompleted code={code} refused={store.unpaid === 'refused'} />}

			{/* ── Cancelled / declined ── */}
			{store.order && !store.error && !store.processing && !store.verificationError && isOrderTerminalUnpaid(store.order.state) && (
				<div class="max-w-2xl mx-auto pt-20 pb-24 px-6 text-center">
					<svg class="w-10 h-10 mx-auto text-[var(--color-accent)] mb-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
						<path stroke-linecap="round" stroke-linejoin="round" stroke-width="1.5" d="M12 9v2m0 4h.01m-6.938 4h13.856c1.54 0 2.502-1.667 1.732-2.5L13.732 4c-.77-.833-1.732-.833-2.5 0L4.268 18.5c-.77.833.192 2.5 1.732 2.5z" />
					</svg>
					<h1 class="font-display text-4xl text-[var(--color-ink)] mb-3" style="line-height: 1.1">
						{store.order.state === 'Cancelled' ? 'Order cancelled' : 'Payment declined'}
					</h1>
					<p class="text-[#5b5a56] text-sm mb-4">
						{store.order.state === 'Cancelled'
							? 'This order was cancelled and no charge was made.'
							: 'The payment for this order was declined. No charge was made — you can try again.'}
					</p>
					<p class="text-xs text-[#5b5a56] mb-8">
						Order code <span class="font-medium text-[var(--color-ink)]">{displayOrderCode(code)}</span>
					</p>
					<div class="flex flex-wrap gap-6 justify-center text-xs tracking-[0.14em] uppercase">
						<Link href="/contact/" class="text-[var(--color-ink)] border-b border-[var(--color-ink)] pb-0.5 hover:opacity-70 transition-opacity">
							Contact support
						</Link>
						<Link href="/checkout/" class="text-[var(--color-ink)] border-b border-[var(--color-ink)] pb-0.5 hover:opacity-70 transition-opacity">
							Try again
						</Link>
					</div>
				</div>
			)}

			{/* ── Confirmation ── */}
			{store.order && !store.error && !store.processing && !store.verificationError && !store.unpaid && !store.loading && !isOrderUnpaid(store.order.state) && !isOrderTerminalUnpaid(store.order.state) && (() => {
				const order = store.order!;
				const activeStep = activeStepFromState(order.state);
				const addr = order.shippingAddress as OrderAddressSnapshot | null | undefined;
				// previous-platform parity: the billing block shows only when it differs from the shipping address.
				const billAddr = order.billingAddress;
				const hasBilling = !!(billAddr?.line1 && (billAddr.line1 !== addr?.line1 || billAddr.postalCode !== addr?.postalCode));
				const fullName = addr?.fullName || '';
				const contactEmail = resolveConfirmationEmail(order, appState.customer?.emailAddress);

				return (
				<div class="max-w-3xl mx-auto pt-8 sm:pt-12 pb-24 px-6">

					{/* ── Hero ── */}
					<div class="text-center mb-12 sm:mb-14">
						<svg class="w-10 h-10 mx-auto text-[var(--color-accent)] mb-5" fill="none" stroke="currentColor" viewBox="0 0 24 24" stroke-width="1.5">
							<circle cx="12" cy="12" r="10" />
							<path stroke-linecap="round" stroke-linejoin="round" d="M8 12.5l2.5 2.5L16 9.5" />
						</svg>
						<h1 class="font-display text-4xl sm:text-5xl text-[var(--color-ink)] mb-3" style="line-height: 1.05">
							Thank you{fullName ? `, ${fullName.split(' ')[0]}` : ''}
						</h1>
						<p class="text-[#5b5a56] text-sm mb-1">
							Your order <span class="font-medium text-[var(--color-ink)]">{displayOrderCode(order.code)}</span> is confirmed
						</p>
						{contactEmail && (
							<p class="text-[#7a7873] text-xs">
								A confirmation is on its way to {contactEmail}
							</p>
						)}
					</div>

					{/* ── Timeline ── */}
					<div class="mb-12 sm:mb-14">
						<div class="flex items-center justify-between max-w-md mx-auto">
							{TIMELINE.map((step, idx) => {
								const isActive = idx <= activeStep;
								const isLast = idx === TIMELINE.length - 1;
								return (
									<div key={step.key} class={`flex items-center ${isLast ? '' : 'flex-1'}`}>
										<div class="flex flex-col items-center">
											<div class={`w-3 h-3 rounded-full border ${isActive ? 'bg-[var(--color-accent)] border-[var(--color-accent)]' : 'bg-[var(--color-parchment)] border-[#D8D1C7]'}`} />
											<span class={`mt-2 font-mono text-[10px] tracking-[0.08em] uppercase ${isActive ? 'text-[var(--color-ink)]' : 'text-[#9B9284]'}`}>
												{step.label}
											</span>
										</div>
										{!isLast && (
											<div class={`flex-1 h-px mx-2 mb-5 ${idx < activeStep ? 'bg-[var(--color-accent)]' : 'bg-[#D8D1C7]'}`} />
										)}
									</div>
								);
							})}
						</div>
					</div>

					{/* ── Order items ── */}
					<div class="border-t border-[#E5E0D8] pt-8 mb-10">
						<h2 class="font-mono text-[11px] tracking-[0.14em] uppercase text-[#5b5a56] mb-5">Your order</h2>
						<ul class="divide-y divide-[#E5E0D8]">
							{order.lines?.map((line) => {
								const { productName, variantLabel } = parseLineName(line.name, line.productName);

								return (
									<li key={line.sku} class="py-4 grid grid-cols-[64px_1fr_auto] gap-4 items-center">
										<div class="w-16 h-20 overflow-hidden bg-[#EFE9DF] rounded-[2px]">
											{line.image ? (
												<OptimizedImage
													class="w-full h-full object-center object-cover"
													src={`${assetUrl(line.image)}?preset=thumb`}
													width={128}
													height={160}
													loading="lazy"
													alt={orderLineLabel({ productName: line.productName, variantName: line.name })}
												/>
											) : (
												<div class="w-full h-full flex items-center justify-center text-[#D8D1C7]">
													<svg class="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
														<path stroke-linecap="round" stroke-linejoin="round" stroke-width="1.5" d="M4 16l4.586-4.586a2 2 0 012.828 0L16 16m-2-2l1.586-1.586a2 2 0 012.828 0L20 14m-6-6h.01M6 20h12a2 2 0 002-2V6a2 2 0 00-2-2H6a2 2 0 00-2 2v12a2 2 0 002 2z" />
													</svg>
												</div>
											)}
										</div>
										<div class="min-w-0">
											<h3 class="text-sm text-[var(--color-ink)] truncate">{productName}</h3>
											{variantLabel && (
												<p class="text-[11px] text-[#7a7873] mt-0.5">{variantLabel}</p>
											)}
											<p class="text-[11px] text-[#7a7873] mt-0.5">Qty {line.quantity}</p>
											{lineBackorderNotice(line) && (
												<p class="text-[12px] text-[var(--color-ink)] mt-1" data-backorder-line>{lineBackorderNotice(line)}</p>
											)}
										</div>
										<span class="text-sm font-medium text-[var(--color-ink)] tabular-nums">
											{formatPrice(line.lineTotal)}
										</span>
									</li>
								);
							})}
						</ul>
						{orderHasBackorder(order) && (
							<p class="text-[12px] text-[var(--color-ink)] mt-4" role="status" data-backorder-order-note>{BACKORDER_ORDER_NOTE}</p>
						)}

						{/* Totals */}
						<div class="border-t border-[#E5E0D8] pt-4 mt-4 space-y-2 max-w-xs ml-auto">
							<div class="flex justify-between text-xs text-[#5b5a56]">
								<span>Subtotal</span>
								<span class="tabular-nums">{formatPrice(order.subtotal)}</span>
							</div>
							{order.shippingTotal > 0 && (
								<div class="flex justify-between text-xs text-[#5b5a56]">
									<span>Shipping</span>
									<span class="tabular-nums">{formatPrice(order.shippingTotal)}</span>
								</div>
							)}
							{order.discountTotal > 0 && (
								<div class="flex justify-between text-xs text-[var(--color-accent)]">
									<span>Discount{order.promotionCode ? ` (${order.promotionCode})` : ''}</span>
									<span class="tabular-nums">-{formatPrice(order.discountTotal)}</span>
								</div>
							)}
							<div class="flex justify-between pt-3 border-t border-[#E5E0D8]">
								<span class="text-sm font-medium text-[var(--color-ink)]">Total</span>
								<span class="text-sm font-medium text-[var(--color-ink)] tabular-nums">{formatPrice(order.grandTotal)}</span>
							</div>
						</div>
					</div>

					{/* ── Details grid ── */}
					<div class="border-t border-[#E5E0D8] pt-8 grid grid-cols-1 sm:grid-cols-2 gap-8 mb-12">
						<div>
							<h3 class="font-mono text-[11px] tracking-[0.14em] uppercase text-[#5b5a56] mb-2">Contact</h3>
							<p class="text-sm text-[var(--color-ink)]">{fullName || '—'}</p>
							{contactEmail && (
								<p class="text-xs text-[#5b5a56] mt-0.5">{contactEmail}</p>
							)}
						</div>

						{addr && (
							<div>
								<h3 class="font-mono text-[11px] tracking-[0.14em] uppercase text-[#5b5a56] mb-2">Shipping to</h3>
								<address class="not-italic text-xs text-[#5b5a56] leading-relaxed">
									{addr.fullName && <div class="text-sm text-[var(--color-ink)]">{addr.fullName}</div>}
									<div>{addr.line1}</div>
									{addr.line2 && <div>{addr.line2}</div>}
									<div>{addr.city}{addr.province ? `, ${addr.province}` : ''} {addr.postalCode}</div>
									<div>{addr.country}</div>
									{addr.phone && <div class="mt-1 text-[#7a7873]">{addr.phone}</div>}
								</address>
							</div>
						)}

						{hasBilling && billAddr && (
							<div>
								<h3 class="font-mono text-[11px] tracking-[0.14em] uppercase text-[#5b5a56] mb-2">Billing to</h3>
								<address class="not-italic text-xs text-[#5b5a56] leading-relaxed">
									{billAddr.fullName && <div class="text-sm text-[var(--color-ink)]">{billAddr.fullName}</div>}
									<div>{billAddr.line1}</div>
									{billAddr.line2 && <div>{billAddr.line2}</div>}
									<div>{billAddr.city}{billAddr.province ? `, ${billAddr.province}` : ''} {billAddr.postalCode}</div>
									<div>{billAddr.country}</div>
								</address>
							</div>
						)}

						{order.shippingMethodName && (
							<div>
								<h3 class="font-mono text-[11px] tracking-[0.14em] uppercase text-[#5b5a56] mb-2">Shipping method</h3>
								<p class="text-sm text-[var(--color-ink)]">{order.shippingMethodName}</p>
							</div>
						)}

						{order.payments?.length ? (
							<div>
								<h3 class="font-mono text-[11px] tracking-[0.14em] uppercase text-[#5b5a56] mb-2">Payment</h3>
								{order.payments.map((payment, idx) => (
									<p key={idx} class="text-sm text-[var(--color-ink)]">{paymentText(payment)}</p>
								))}
							</div>
						) : null}

						{order.fulfillments?.length ? (
							<div>
								<h3 class="font-mono text-[11px] tracking-[0.14em] uppercase text-[#5b5a56] mb-2">Shipment</h3>
								{order.fulfillments.map((f, idx) => (
									<div key={idx}>
										<p class="text-sm text-[var(--color-ink)] capitalize">{f.state}</p>
										{f.trackingCode && (
											<p class="text-xs text-[#5b5a56] mt-0.5">{f.carrier ? `${f.carrier} · ` : ''}{f.trackingCode}</p>
										)}
									</div>
								))}
							</div>
						) : null}
					</div>

					{/* ── Footer ── */}
					<div class="border-t border-[#E5E0D8] pt-8 text-center">
						<Link href="/shop/" class="inline-flex items-center text-xs tracking-[0.14em] uppercase text-[var(--color-ink)] border-b border-[var(--color-ink)] pb-0.5 hover:opacity-70 transition-opacity">
							Continue shopping →
						</Link>
						<p class="text-[11px] text-[#7a7873] mt-5">
							Questions? <Link href="/contact/" class="underline underline-offset-2 hover:text-[var(--color-ink)]">Get in touch</Link>
						</p>
					</div>
				</div>
				);
			})()}
		</div>
	);
});

export default component$(() => {
	return <ConfirmationPage />;
});
