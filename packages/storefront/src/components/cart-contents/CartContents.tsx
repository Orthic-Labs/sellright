import { shippingDateText } from '~/utils/shipping-label';
import { BACKORDER_ORDER_NOTE, hasBackorderLine, lineBackorderNotice } from '~/utils/backorder';
import { component$, useContext, useSignal, useTask$, $ } from '@qwik.dev/core';
import { Link, useLocation } from '@qwik.dev/router';
import { OptimizedImage } from '~/components/ui/LazyImage';
import { APP_STATE } from '~/constants';
import { getProductDetail } from '~/providers/shop/products/products';
import { formatPrice } from '~/utils';
import { normalizeOptionSeparators } from '~/utils/line-label';
import { isCheckoutPage } from '~/utils/route-helpers';
import { isImageCached } from '~/utils/image-cache';
import { useCart, updateCartLineQuantity, removeCartLine } from '~/contexts/CartContext';
import { isLineAvailable, remainingQuantity, type Cart } from '~/sellright/types/cart';
import { StockWarning } from '../cart/StockWarning';
import { FreeShippingProgressView, QuantityDropdown, TrashIcon, hasView, platformAction } from '~/platform/gateway';
import { projectQuantityOptions } from '~/platform/controllers/project';
import { discountedSubtotalCents, shippingCountry } from '~/platform/controllers/cart-props';
import { productPath } from '~/platform/product-path';
import { resolveAssetPath } from '~/sellright/types/catalog';


// Image preloading function for cart product links
const handleProductLinkClick = $((productSlug: string, featuredAssetPreview?: string) => {
	const targetImageUrl = featuredAssetPreview ? featuredAssetPreview.replace('?preset=thumb', '?preset=xl') : '/asset_placeholder.webp';
	isImageCached(targetImageUrl).then((cached) => {
		if (!cached) {
			const img = new Image();
			img.src = targetImageUrl;
		}
	});
});

export default component$<{
	/** Display-only cart to render instead of the context's (checkout's server-read summary, L11). Actions still use the context. */
	cart?: Cart;
	/** #412: the line thumbnails are the page's largest early content (the cacheable checkout shell's summary): fetch them at high
	 *  priority. Off by default, so every other render is unchanged. */
	priorityThumbnails?: boolean;
}>((props) => {

	const location = useLocation();
	const appState = useContext(APP_STATE);
	const cartState = useCart();
	const shown = props.cart ?? cartState.cart;
	const currentOrderLineSignal = useSignal<{ id: string; value: number }>();
	const isCheckoutView = isCheckoutPage(location.url.toString());
	// A converted cart is an order, not a cart: its lines are read-only.
	const isConverted = shown.status === 'converted';
	const isInEditableUrl = !isCheckoutView && !isConverted;
	const currencyCode = shown.currency || 'USD';

	const productNameCache = useSignal<Record<string, string>>({});
	const expandedDropdowns = useSignal<Set<string>>(new Set());

	// Component-level handlers — avoid .map() params crossing $() boundary
	const handleRemoveItem$ = $((e: Event) => {
		const btn = (e.target as HTMLElement).closest('[data-sku], [data-variant-id]') as HTMLElement;
		if (!btn) return;
		const sku = btn.dataset.sku ?? btn.dataset.variantId!;
		removeCartLine(cartState, sku).then(() => {
			if (cartState.cart.lines.length === 0) {
				appState.showCart = false;
			}
		}).catch(() => {});
	});

	const handleLinkClick$ = $((e: Event) => {
		const el = (e.target as HTMLElement).closest('[data-slug]') as HTMLElement;
		if (!el) return;
		handleProductLinkClick(el.dataset.slug!, el.dataset.preview || undefined);
	});

	const handleStockRemove$ = $((sku: string) => {
		removeCartLine(cartState, sku);
	});

	const handleQtyChange$ = $((value: number | string, id: string) => {
		const key = id.replace('quantity-', '');
		if (value === '10+') {
			expandedDropdowns.value = new Set([...expandedDropdowns.value, key]);
		} else {
			currentOrderLineSignal.value = { id: key, value: +value };
		}
	});

	useTask$(({ track, cleanup }) => {
		track(() => currentOrderLineSignal.value);
		let id: NodeJS.Timeout;
		if (currentOrderLineSignal.value) {
			id = setTimeout(async () => {
				try {
					await updateCartLineQuantity(
						cartState,
						currentOrderLineSignal.value!.id,
						currentOrderLineSignal.value!.value
					);
				} catch (_error) {
					// silent
				}
			}, 300);
		}
		cleanup(() => {
			if (id) {
				clearTimeout(id);
			}
		});
	});

	// Fill in a product name for any native cart line whose enrichment lacks
	// one (an older/foreign cart mirror, or a line added before the catalog
	// resolved a name) — keyed by slug so it's fetched at most once per name.
	useTask$(async ({ track }) => {
		const lines = track(() => cartState.cart.lines);

		for (const line of lines) {
			if (!line.slug || line.name) continue;
			if (productNameCache.value[line.slug]) continue;
			try {
				const product = await getProductDetail(line.slug);
				if (product?.name) {
					productNameCache.value = {
						...productNameCache.value,
						[line.slug]: product.name
					};
				}
			} catch (error) {
				console.error('Error fetching product details for slug:', line.slug, error);
			}
		}
	});

	// Helper: strip product name prefix from variant name
	const variantLabel = (variantName: string, productName: string) => {
		const stripped = variantName.replace(productName, '').trim();
		return stripped.startsWith('-') ? stripped.substring(1).trim() : stripped;
	};

	return (
		<div class="flow-root w-full">
			<ul class={`divide-y w-full ${isCheckoutView ? 'divide-[rgba(var(--color-accent-rgb),0.25)]' : 'divide-[rgba(17,17,17,0.08)]'}`}>
				{/* Render native cart lines (the server-owned cart) */}
				{shown.lines.map((line) => {
					// The server names the product a line belongs to (productName/productSlug); the line's own name is the variant.
					const productSlug = line.productSlug || line.slug || '';
					const productName = line.productName ||
						productNameCache.value[productSlug] ||
						line.name ||
						productSlug.split('-').map(word => word.charAt(0).toUpperCase() + word.slice(1)).join(' ');

					const linePrice = line.lineSubtotal;
					// Availability of an existing order's lines is not a purchase precondition (it excludes the order's own allocation).
					const isOOS = !isConverted && !isLineAvailable(line);
					const remaining = remainingQuantity(line);
					// Quantity options for the dropdown (a project*() result: plain data for the L2 component). `remaining === null` is the
					// fail-closed-safe "uncapped" case — bounded to a sane dropdown size, never treated as literally infinite.
					const maxQty = remaining === null ? Math.max(line.quantity, 99) : Math.max(remaining, line.quantity);
					const quantityOpts = projectQuantityOptions(maxQty, expandedDropdowns.value.has(line.sku));
					// #401: one separator everywhere. The add path's options read "Small / Storm grey"; the server's variant name
					// ("Small - Storm grey") after a sync or reload is shown the same way (hyphens inside a word stay).
					const vLabel = normalizeOptionSeparators(line.options ?? (line.productName ? line.name : variantLabel(line.name, productName)));

					// Also the image's key: Qwik keeps a server-rendered child's first props, so a newer cart's image must be a new one.
					const imageAlt = line.productName ? `${line.productName}, ${line.name}` : `Image of: ${line.name}`;
					const imageSrc = resolveAssetPath(line.image) || '/asset_placeholder.webp';

					return (
						<li key={line.sku} class="py-5 grid grid-cols-[88px_minmax(0,1fr)_auto] gap-4 w-full">
							{/* Image — square crop, no border radius for editorial feel */}
							<div class={`shrink-0 w-[88px] h-[112px] overflow-hidden ${isCheckoutView ? 'bg-[rgba(253,250,246,0.06)]' : 'bg-[rgba(17,17,17,0.04)]'}`}>
								{/* #412: a separate element, so a render without priority serializes exactly as before. */}
								{props.priorityThumbnails ? (
									<OptimizedImage
										key={`${imageSrc} ${imageAlt}`}
										class="w-full h-full object-center object-cover"
										src={imageSrc}
										width={160}
										height={200}
										loading={isCheckoutView ? 'eager' : 'lazy'}
										priority
										responsive="thumbnail"
										alt={imageAlt}
									/>
								) : (
									<OptimizedImage
										key={`${imageSrc} ${imageAlt}`}
										class="w-full h-full object-center object-cover"
										src={imageSrc}
										width={160}
										height={200}
										loading={isCheckoutView ? 'eager' : 'lazy'}
										responsive="thumbnail"
										alt={imageAlt}
									/>
								)}
							</div>

							{/* Product Details */}
							<div class="flex flex-col justify-between min-w-0">
								<div class="min-w-0">
									<h3 class={`text-[15px] font-normal leading-snug line-clamp-2 [overflow-wrap:anywhere] font-heading ${isCheckoutView ? 'text-[#FDFAF6]' : 'text-[#1A1A1A]'}`}>
										{productSlug ? (
											<Link
												href={productPath(productSlug)}
												data-slug={productSlug}
								data-preview={resolveAssetPath(line.image) || ''}
								onClick$={handleLinkClick$}
											>
												{productName}
											</Link>
										) : (
											<span>{productName}</span>
										)}
									</h3>
									{vLabel && (
										<p class={`text-[11px] mt-0.5 tracking-wide ${isCheckoutView ? 'text-[rgba(253,250,246,0.48)]' : 'text-[rgba(26,26,26,0.5)]'}`}>
											{vLabel}
										</p>
									)}
									{line.isPreOrder && (
										<span class="inline-flex items-center gap-1.5 px-2.5 py-1 text-[10px] tracking-[1.5px] uppercase font-heading mt-1 border border-[var(--color-accent)]/30 text-[var(--color-accent)] bg-[var(--color-accent)]/5">
											Pre-order
											{shippingDateText(line) && (
												<span class="text-[#8a6d4a]">· Ships {shippingDateText(line)}</span>
											)}
										</span>
									)}
									{/* #446: a backorder line (live cart read: `backorder === true`) says when it ships; the label is the API's. */}
									{lineBackorderNotice(line) && (
										<p data-backorder-line class={`text-[13px] font-semibold mt-1 leading-snug ${isCheckoutView ? 'text-[rgb(253,250,246)]' : 'text-[#1A1A1A]'}`}>
											{lineBackorderNotice(line)}
										</p>
									)}
								</div>

								{/* Stock warning */}
								{!isConverted && (
									<StockWarning
										line={line}
										sku={line.sku}
										onRemove$={handleStockRemove$}
									/>
								)}

								{/* Qty — hidden for OOS */}
								{!isOOS && (
									<div class="flex items-center mt-3">
										{isInEditableUrl ? (
											<QuantityDropdown
												id={`quantity-${line.sku}`}
												value={line.quantity}
												options={quantityOpts}
												theme={isCheckoutView ? 'dark' : 'light'}
												disabled={!isInEditableUrl}
												onChange$={platformAction('cart.quantity-select', handleQtyChange$)}
											/>
										) : (
											<span class={`text-[12px] ${isCheckoutView ? 'text-[rgba(253,250,246,0.7)]' : 'text-[rgba(26,26,26,0.7)]'}`}>Qty {line.quantity}</span>
										)}
									</div>
								)}
							</div>

							{/* Price + Remove */}
							<div class="flex flex-col items-end justify-between min-w-[84px]">
								<span class={`text-right text-[14px] font-medium shrink-0 tabular-nums ${isCheckoutView ? 'text-[#FDFAF6]' : 'text-[#1A1A1A]'}`}>
									{formatPrice(linePrice, currencyCode)}
								</span>
								{isInEditableUrl && (
									<button
										data-sku={line.sku}
										aria-label="Remove item"
										class={`min-w-[44px] min-h-[44px] flex items-center justify-center -mr-3 -mb-2 transition-colors duration-150 cursor-pointer bg-transparent border-0 ${isCheckoutView ? 'text-[rgba(253,250,246,0.35)] hover:text-[rgba(253,250,246,0.7)]' : 'text-[rgba(26,26,26,0.28)] hover:text-[rgba(26,26,26,0.65)]'}`}
										onClick$={handleRemoveItem$}
									>
										<TrashIcon />
									</button>
								)}
							</div>
						</li>
					);
				})}

			</ul>
			{hasBackorderLine(shown.lines) && (
				<p data-backorder-order-note role="status" aria-live="polite" class={`text-[13px] font-medium leading-snug pt-3 border-t ${isCheckoutView ? 'text-[rgb(253,250,246)] border-[rgba(var(--color-accent-rgb),0.25)]' : 'text-[#1A1A1A] border-[rgba(17,17,17,0.08)]'}`}>
					{BACKORDER_ORDER_NOTE}
				</p>
			)}
			{/* A17 mount point: a free-shipping progress hint under the line list. A brand's slot wins; without one the drawer (not the
			    checkout summary) shows the base bar, fed by the server's tier. */}
			{(hasView('cart.free-shipping-progress') || !isCheckoutView) && (
				<FreeShippingProgressView
					currencyCode={currencyCode}
					subtotalCents={shown.subtotal}
					lineCount={shown.lines.length}
					isCheckoutView={isCheckoutView}
					countryCode={shippingCountry(appState.shippingAddress.countryCode)}
					discountedSubtotalCents={discountedSubtotalCents(shown.subtotal, shown.discountTotal)}
					freeShipping={appState.freeShipping ?? null}
				/>
			)}
		</div>
	);
});
