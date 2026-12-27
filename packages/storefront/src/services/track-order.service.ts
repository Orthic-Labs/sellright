import { server$ } from '@qwik.dev/router';
import { withVisitorIp } from '~/utils/sellright-visitor-ip.server';
import { trackOrder } from '~/sellright/content';
import type { TrackedOrder } from '~/sellright/types/content';

export interface OrderTrackingResult {
  order?: TrackedOrder;
  error?: string;
  success: boolean;
}

/** Guest order tracking — SellRight REST (`GET /v1/shop/track`, code + email),
 *  typed end to end through `~/sellright/content` and `TrackedOrder`. No
 *  legacy shape involved — `OrderDetails`/`OrderTracking` render the
 *  API's own native fields directly. */
export const trackOrderServer = server$(async function (orderCode: string, email: string, turnstileToken?: string): Promise<OrderTrackingResult> {
  // The engine limits look-ups per visitor: without the visitor's address everybody shares the storefront's.
  return withVisitorIp(this, () => trackOrder(orderCode, email, turnstileToken));
});
