import { component$, $ } from '@qwik.dev/core';
import { Link } from '@qwik.dev/router';
import { OptimizedImage } from '~/components/ui';
import { preloadImage } from '~/utils/image-cache';
import Price from './Price';

/** Native catalog tile props — image/price are plain values (no featuredAsset/
 *  priceWithTax union), matching `CatalogListItem` from `~/sellright/types/catalog`.
 *
 *  `productAsset`/`productName`/`priceWithTax` below are a narrow, deprecated
 *  compatibility path kept ONLY because `routes/index.tsx` (homepage, out of
 *  scope for this conversion) still constructs its product grid from the
 *  legacy `search()` shape and passes those prop names directly. Every owned
 *  call site (shop, search, collections) passes the native props instead —
 *  do not add new callers of the legacy names.
 */
interface ProductCardProps {
  slug: string;
  name?: string;
  image?: string | null;
  price?: number | null;
  /** Highest variant price, cents: the card shows `min - max` (see Price). */
  maxPrice?: number | null;
  salePrice?: number | null;
  preOrderPrice?: number | null;
  isPreOrder?: boolean;
  inStock?: boolean;
  /** ADR-0001: availability not read yet (shell). Neither Sold Out nor in-stock presentation, no badges; nothing is purchasable
   *  from a card. A failed read is passed as `inStock={false}` (fail closed). */
  pending?: boolean;
  /** ADR-0001 DP-1: price not read yet (or failed): the price keeps its space with a placeholder. */
  pricePending?: boolean;
  /** First card of the grid (LCP candidate): eager, fetchpriority=high, async decode. */
  priority?: boolean;
  /** Other above-the-fold cards: eager and discoverable, normal fetch priority. */
  eager?: boolean;
  /** #425: an eager card that must not compete with the LCP image for bandwidth: fetchpriority=low. */
  lowPriority?: boolean;
  skeleton?: boolean;
  /** The product link from platform/product-path.ts. Absent: the documented default product path below. */
  href?: string;
  /** @deprecated legacy alias for `name` — routes/index.tsx only */
  productName?: string;
  /** @deprecated legacy alias for `image` — routes/index.tsx only */
  productAsset?: { preview: string } | null;
  /** @deprecated legacy alias for `price` — routes/index.tsx only */
  priceWithTax?: number | { min: number; max: number } | { value: number } | null;
}

export default component$((props: ProductCardProps) => {
	const {
		slug,
		priority = false,
		eager = false,
		lowPriority = false,
		skeleton = false,
		salePrice = null,
		preOrderPrice = null,
		isPreOrder = false,
	} = props;
	// Fail closed: only an explicit live `inStock === true` is available. Omitted/undefined stock renders the
	// unavailable state, and the pre-order flag never presents without live stock.
	const pending = props.pending === true;
	const available = props.inStock === true;
	const preOrder = isPreOrder && available && !pending;
	/** Shows the unavailable state only once availability is known. */
	const soldOut = !available && !pending;
	const name = props.name ?? props.productName;
	const image = props.image ?? props.productAsset?.preview ?? null;
	const price = props.price ?? legacyPriceWithTaxToNumber(props.priceWithTax);
	const isLoading = skeleton || !name;

	const handleCardClick = $(() => {
		if (image) {
			preloadImage(image + '?preset=xl');
		}
	});

	// Same DOM structure in both states — only inner content is conditional
	const outer = (
		<div class="overflow-hidden bg-[var(--color-parchment)] border-b border-r border-[var(--color-card-border)] transition-[background-color,box-shadow,border-color] duration-300 group-hover:bg-[var(--color-parchment-hover)] group-hover:shadow-[0_8px_24px_rgba(0,0,0,0.08)] group-hover:border-[var(--color-accent)]/20 flex flex-col">

			{/* Image area — always 3:4 */}
			<div class="relative overflow-hidden bg-[var(--color-image-bg)] flex-shrink-0 aspect-[3/4] ring-1 ring-inset ring-black/5" data-card-media={pending ? '' : undefined}>
				{isLoading ? (
					<div class="w-full h-full animate-pulse" />
				) : (
					<>
						{/* #615: while pending the badge is there without its text and not displayed; global.css shows it on a card marked sold out. */}
						{(soldOut || pending) && (
							<div
								class="absolute top-0 left-0 z-10 bg-[var(--color-ink)] text-white px-3 py-1.5 text-[13px] font-normal uppercase tracking-[2px] font-heading"
								data-out-badge={pending ? '' : undefined}
							>
								{pending ? null : 'Sold Out'}
							</div>
						)}
						{!isPreOrder && salePrice != null && available && (
							<div class="absolute top-0 left-0 z-10 bg-[var(--color-accent)] text-[var(--color-ink)] px-3 py-1.5 text-[13px] font-normal uppercase tracking-[2px] font-heading">
								Sale
							</div>
						)}
						{preOrder && (
							<div class="absolute top-0 left-0 z-10 bg-[var(--color-ink)] text-[var(--color-accent)] px-3 py-1.5 text-[13px] font-normal uppercase tracking-[2px] font-heading">
								Pre-order
							</div>
						)}
						<OptimizedImage
							src={image || '/asset_placeholder.webp'}
							class={`w-full h-full object-cover object-center transition-transform duration-500 ease-out group-hover:scale-[1.03] ${
								soldOut ? 'opacity-50' : ''
							}`}
							width={400}
							height={500}
							loading={priority || eager ? 'eager' : 'lazy'}
							priority={priority}
							fetchPriority={priority ? 'high' : lowPriority ? 'low' : 'auto'}
							decoding="async"
							responsive="productCard"
							alt={name}
						/>
					</>
				)}
			</div>

			{/* Info area — same height/padding in both states */}
			<div class="border-t border-[var(--color-card-border)] flex flex-col gap-1 px-4 py-4">
				{isLoading ? (
					<>
						<div class="h-[17px] bg-[var(--color-card-border)] rounded w-3/4 animate-pulse" />
						<div class="h-[19px] bg-[var(--color-card-border)] rounded w-1/3 mt-1.5 animate-pulse" />
					</>
				) : (
					<>
						<h3
							class={`font-heading font-normal text-[20px] leading-tight tracking-tight ${
								soldOut ? 'text-[var(--color-ink-soft)]' : 'text-[var(--color-ink)]'
							}`}
							data-card-name={pending ? '' : undefined}
						>
							{name}
						</h3>

						<div class="flex items-baseline gap-2 mt-1.5">
							<Price
								price={price}
								maxPrice={props.maxPrice ?? null}
								forcedClass={`font-heading font-normal text-[19px] text-[var(--color-ink)] ${soldOut ? 'text-[var(--color-ink-muted)]' : ''}`}
								pending={props.pricePending === true}
								salePrice={salePrice}
								preOrderPrice={preOrderPrice}
								isPreOrder={preOrder}
								originalPriceClass="font-heading text-[var(--color-ink-muted)]"
								currencyCode="USD"
							/>
						</div>

						<div class="opacity-0 translate-y-1 group-hover:opacity-100 group-hover:translate-y-0 transition-[opacity,transform] duration-200 ease-out mt-1 pt-1">
							<div class="flex items-center gap-2">
								<div class="w-5 h-px bg-[var(--color-accent)] flex-shrink-0"></div>
								<span class="text-[13px] tracking-[2.5px] uppercase text-[var(--color-accent)] font-normal font-heading">
									{preOrder ? 'Pre-order now' : soldOut ? 'Notify me' : 'View product'}
								</span>
							</div>
						</div>
					</>
				)}
			</div>
		</div>
	);

	if (isLoading) {
		return <div class="group block">{outer}</div>;
	}

	return (
		<Link
			href={props.href ?? `/products/${slug}/`}
			// Bundles only: data prefetch ran every route loader (layout identity/maintenance/auth + page data) per visible link (#362).
			prefetch="js"
			class="group block active:scale-[0.97] transition-transform duration-150"
			onClick$={handleCardClick}
		>
			{outer}
		</Link>
	);
});

/** @deprecated Normalizes the legacy `priceWithTax` union (number | {min,max} |
 *  {value}) down to a single display price, for the routes/index.tsx
 *  compatibility path only. New code should always pass `price` directly. */
function legacyPriceWithTaxToNumber(priceWithTax: ProductCardProps['priceWithTax']): number | null {
	if (typeof priceWithTax === 'number') return priceWithTax;
	if (priceWithTax && typeof priceWithTax === 'object') {
		if ('value' in priceWithTax && typeof priceWithTax.value === 'number') return priceWithTax.value;
		if ('min' in priceWithTax && typeof priceWithTax.min === 'number') return priceWithTax.min;
	}
	return null;
}
