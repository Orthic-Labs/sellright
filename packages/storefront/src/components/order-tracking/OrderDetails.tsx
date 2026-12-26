import { shippingDateText } from '~/utils/shipping-label';
import { component$ } from '@qwik.dev/core';
import type { TrackedOrder } from '~/sellright/types/content';
import { formatPrice, formatDateTime } from '~/utils';
import {
  formatShipDate,
  getPreOrderShippingText,
  getMaskedTrackingCode,
  getOrderStatus,
  getTrackingInfo,
  getTrackingUrl,
  hasPreOrderItems,
  lineImageSrc,
} from './order-details-utils';
import { BACKORDER_ORDER_NOTE, lineBackorderNotice, orderHasBackorder } from '~/utils/backorder';
import { orderLineLabel } from '~/utils/line-label';
import { displayOrderCode } from '~/utils/order-code';
import { OptimizedImage } from '~/components/ui/LazyImage';

interface OrderDetailsProps {
  order: TrackedOrder;
}

export const OrderDetails = component$<OrderDetailsProps>(({ order }) => {
  const trackingInfo = getTrackingInfo(order);
  const orderStatus = getOrderStatus(order);

  return (
    <div class="space-y-8">
      {/* Order Header - Compact with total in header */}
      <div class="flex flex-col sm:flex-row sm:items-start sm:justify-between pb-4 border-b border-[#E5E0D8] gap-3">
        <div class="flex flex-col gap-1">
          <h2 class="text-3xl font-heading font-normal text-[#141210]">Order {displayOrderCode(order.code)}</h2>
          {/* Order Status moved to center-left */}
          <div class="mt-2">
            <div class={`inline-flex items-center gap-2 px-3 py-1.5 ${orderStatus.bgColor} rounded-[3px] text-sm font-medium ${orderStatus.color}`}>
              <div class="text-lg">{orderStatus.icon}</div>
              <div>
                <div class="font-semibold">{orderStatus.status}</div>
                <div class="text-xs mt-0.5 opacity-90">{orderStatus.description}</div>
              </div>
            </div>
          </div>
        </div>
        {/* Order Total moved to top right */}
        <div class="text-right">
          <div class="text-sm font-medium text-[#645541]">Order Total</div>
          <p class="text-2xl font-bold text-[#141210]">
            {formatPrice(order.grandTotal, order.currency)}
          </p>
          <p class="text-sm text-[#7A7166]">
            {order.lines.length} item{order.lines.length !== 1 ? 's' : ''}
          </p>
        </div>
      </div>

      {/* Tracking Notice for Pre-orders (when no tracking available yet) */}
      {!trackingInfo.hasTracking && hasPreOrderItems(order) && (
        <div class="bg-[var(--color-parchment)] border border-[#E5E0D8] rounded-[3px] p-6">
          <h3 class="text-lg font-medium text-[#141210] mb-4 flex items-center gap-2">
            <svg class="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M12 8v4l3 3m6-3a9 9 0 11-18 0 9 9 0 0118 0z" />
            </svg>
            Pre-order Shipping Notice
          </h3>
          {(() => {
            const shipText = getPreOrderShippingText(order);
            return shipText ? (
              <div class="text-[#645541]">
                <span class="font-medium">Expected ship date: </span>
                <span>{shipText}</span>
                <p class="text-sm text-[#7A7166] mt-2">Tracking information will be provided once your pre-order ships.</p>
              </div>
            ) : (
              <div class="text-[#645541]">
                <p class="font-medium">Expected ship date to be announced</p>
                <p class="text-sm text-[#7A7166] mt-2">We'll notify you with tracking information once your pre-order ships.</p>
              </div>
            );
          })()}
        </div>
      )}

      {/* Standard Tracking Notice for regular orders (when no tracking available yet) */}
      {!trackingInfo.hasTracking && !hasPreOrderItems(order) && order.state === 'Paid' && (
        <div class="bg-[var(--color-parchment)] border border-[#E5E0D8] rounded-[3px] p-6">
          <h3 class="text-lg font-medium text-[#141210] mb-2 flex items-center gap-2">
            <svg class="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z" />
            </svg>
            Tracking Information
          </h3>
          <p class="text-[#645541]">Tracking will be updated once your order ships.</p>
        </div>
      )}

      {/* Tracking Information */}
      {trackingInfo.hasTracking && (
        <div class="bg-[var(--color-parchment)] border border-[#E5E0D8] rounded-[3px] p-6">
          <h3 class="text-lg font-medium text-[#141210] mb-4 flex items-center gap-2">
            <svg class="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M9 12l2 2 4-4m6 2a9 9 0 11-18 0 9 9 0 0118 0z" />
            </svg>
            Tracking Information
          </h3>
          <div class="grid sm:grid-cols-2 gap-4">
            <div>
              <p class="text-sm font-medium text-[#141210]">Tracking Number</p>
              <a
                href={getTrackingUrl(trackingInfo.trackingCode, trackingInfo.carrier)}
                target="_blank"
                rel="noopener noreferrer"
                class="text-[#645541] font-mono text-lg hover:text-[#141210] underline underline-offset-2"
              >
                {getMaskedTrackingCode(trackingInfo.trackingCode)}
              </a>
            </div>
            <div>
              <p class="text-sm font-medium text-[#141210]">Carrier</p>
              <p class="text-[#645541]">{trackingInfo.carrier}</p>
            </div>
          </div>
          <a
            href={getTrackingUrl(trackingInfo.trackingCode, trackingInfo.carrier)}
            target="_blank"
            rel="noopener noreferrer"
            class="mt-4 inline-flex bg-transparent border border-[#141210] text-[#141210] px-6 py-2 rounded-[3px] hover:bg-[#F5F0E8] transition-colors duration-200 font-medium items-center gap-2"
          >
            <svg class="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M10 6H6a2 2 0 00-2 2v10a2 2 0 002 2h10a2 2 0 002-2v-4M14 4h6m0 0v6m0-6L10 14" />
            </svg>
            Track Package
          </a>
        </div>
      )}

      {orderHasBackorder(order) && (
        <p class="text-sm text-[#645541] font-medium" data-backorder-order-note>{BACKORDER_ORDER_NOTE}</p>
      )}

      {/* Order Items */}
      <div class="bg-white border border-[#E5E0D8] rounded-[3px] overflow-hidden">
        <div class="bg-[var(--color-parchment)] px-6 py-4 border-b border-[#E5E0D8]">
          <h3 class="text-lg font-semibold text-[#141210]">Order Items</h3>
        </div>
        <div class="divide-y divide-[#E5E0D8]">
          {order.lines.map((line, index) => (
            <div key={`${line.sku}-${index}`} class="p-6 flex gap-4">
              {/* Line image — /v1/shop/track returns the current variant (or product) image path, as the previous platform's tracking page showed. */}
              {(() => {
                const src = lineImageSrc(line);
                return src ? (
                  <div class="flex-shrink-0 w-20 border border-[#E5E0D8] rounded-[3px] overflow-hidden">
                    <div class="relative aspect-[4/5]">
                      <OptimizedImage src={src} alt={orderLineLabel({ productName: line.productName, variantName: line.name })} class="w-full h-full object-cover object-center" width={80} height={100} loading="lazy" />
                    </div>
                  </div>
                ) : null;
              })()}
              {/* Product details */}
              <div class="flex-1 flex flex-col justify-between">
                <div>
                  <h4 class="font-semibold text-[#141210]">{orderLineLabel({ productName: line.productName, variantName: line.name })}</h4>
                  <p class="text-sm text-[#7A7166] mt-1">SKU: {line.sku}</p>
                  {/* #446: a backorder line says when it ships (the order read's snapshot; the label is the API's). */}
                  {lineBackorderNotice(line) && (
                    <p class="text-sm text-[#645541] font-medium mt-2" data-backorder-line>{lineBackorderNotice(line)}</p>
                  )}
                  {/* Show ship date for pre-order items */}
                  {line.isPreOrder && (
                    <div class="mt-2">
                      {shippingDateText(line) ? (
                        <p class="text-sm text-[#645541] font-medium">
                          Expected to ship: {shippingDateText(line, (date) => formatShipDate(new Date(date)))}
                        </p>
                      ) : (
                        <p class="text-sm text-[#645541] font-medium">
                          Ship date to be announced
                        </p>
                      )}
                    </div>
                  )}
                </div>
                <div class="flex items-center justify-between mt-3">
                  <span class="text-sm text-[#645541] font-medium">Qty: {line.quantity}</span>
                  <div class="text-right">
                    <p class="font-semibold text-[#141210]">
                      {formatPrice(line.lineTotal, order.currency)}
                    </p>
                    <p class="text-sm text-[#7A7166]">
                      {formatPrice(line.unitPrice, order.currency)} each
                    </p>
                  </div>
                </div>
              </div>
            </div>
          ))}
        </div>
      </div>

      {/* Order Summary & Shipping - More Compact */}
      <div class="grid lg:grid-cols-2 gap-6">
        {/* Order Summary */}
        <div class="bg-white border border-[#E5E0D8] rounded-[3px] p-5">
          <h3 class="text-lg font-semibold text-[#141210] mb-3">Order Summary</h3>
          <div class="space-y-2">
            <div class="flex justify-between text-sm">
              <span class="text-[#645541]">Subtotal</span>
              <span class="font-medium">{formatPrice(order.subtotal, order.currency)}</span>
            </div>
            {order.discountTotal > 0 && (
              <div class="flex justify-between text-sm">
                <span class="text-[#645541]">Discount</span>
                <span class="font-medium">-{formatPrice(order.discountTotal, order.currency)}</span>
              </div>
            )}
            {order.shippingTotal > 0 && (
              <div class="flex justify-between text-sm">
                <span class="text-[#645541]">Shipping</span>
                <span class="font-medium">{formatPrice(order.shippingTotal, order.currency)}</span>
              </div>
            )}
            {order.taxTotal > 0 && (
              <div class="flex justify-between text-sm">
                <span class="text-[#645541]">Tax</span>
                <span class="font-medium">{formatPrice(order.taxTotal, order.currency)}</span>
              </div>
            )}
            <div class="border-t border-[#E5E0D8] pt-2">
              <div class="flex justify-between">
                <span class="font-semibold text-[#141210]">Total</span>
                <span class="font-semibold text-[#141210]">
                  {formatPrice(order.grandTotal, order.currency)}
                </span>
              </div>
            </div>
          </div>
        </div>

        {/* Shipping Address */}
        {order.shippingAddress && (
          <div class="bg-white border border-[#E5E0D8] rounded-[3px] p-5">
            <h3 class="text-lg font-semibold text-[#141210] mb-3 flex items-center gap-2">
              <svg class="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M17.657 16.657L13.414 20.9a1.998 1.998 0 01-2.827 0l-4.244-4.243a8 8 0 1111.314 0z" />
                <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M15 11a3 3 0 11-6 0 3 3 0 016 0z" />
              </svg>
              Shipping Address
            </h3>
            <div class="text-[#645541] space-y-1 text-sm">
              {order.shippingAddress.fullName && <p class="font-medium text-[#141210]">{order.shippingAddress.fullName}</p>}
              {order.shippingAddress.line1 && <p>{order.shippingAddress.line1}</p>}
              {order.shippingAddress.line2 && (
                <p>{order.shippingAddress.line2}</p>
              )}
              <p>
                {order.shippingAddress.city}, {order.shippingAddress.province} {order.shippingAddress.postalCode}
              </p>
              <p>{order.shippingAddress.country}</p>
              {order.shippingAddress.phone && (
                <p class="text-[#7A7166] mt-2">
                  Phone: {order.shippingAddress.phone}
                </p>
              )}
            </div>
          </div>
        )}
      </div>

      {/* Payment Information - More Compact */}
      {order.payments.length > 0 && (
        <div class="bg-white border border-[#E5E0D8] rounded-[3px] p-5">
          <h3 class="text-lg font-semibold text-[#141210] mb-3 flex items-center gap-2">
            <svg class="w-5 h-5" fill="none" stroke="currentColor" viewBox="0 0 24 24">
              <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M3 10h18M7 15h1m4 0h1m-7 4h12a3 3 0 003-3V8a3 3 0 00-3-3H6a3 3 0 00-3 3v8a3 3 0 003 3z" />
            </svg>
            Payment Information
          </h3>
          {order.payments.map((payment, index) => (
            <div key={`${payment.method}-${index}`} class="flex justify-between items-center">
              <div>
                <p class="font-medium text-[#141210] text-sm">
                  {payment.method.replace(/([A-Z])/g, ' $1').trim()}
                </p>
                <p class="text-sm text-[#7A7166]">
                  {payment.state} • {formatDateTime(new Date(payment.createdAt))}
                </p>
              </div>
              <p class="font-semibold text-[#141210]">
                {formatPrice(payment.amount, order.currency)}
              </p>
            </div>
          ))}
        </div>
      )}
    </div>
  );
});
