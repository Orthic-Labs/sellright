import { component$, useVisibleTask$, type QRL } from '@qwik.dev/core';

export const PaymentFormLoading = () => <div style="padding:12px 0;font-size:12px;color:rgba(100,85,65,0.5);">Loading secure payment…</div>;

/** In the place of Stripe's card form while the wallet buttons load (#682). Says when the shopper gets to it. */
export const PaymentFormToCome = component$<{ onView$: QRL<() => void> }>((props) => {
	useVisibleTask$(() => { void props.onView$(); });
	return <div><PaymentFormLoading /></div>; // an element of its own: without one the task would run at once, not in view
});
