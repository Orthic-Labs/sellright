import { $, component$, useSignal, useVisibleTask$, type QRL } from '@qwik.dev/core';
import { Link } from '@qwik.dev/router';
import { productPath } from '~/platform/product-path';
import { closeModalDialog, openModalDialog } from '~/utils/modal-dialog';
import { pictureSrcset, pictureUrl, type Picture } from './picture';

interface Props { pictures: Picture[]; first: number; total: number; name: string; at: number; opener?: HTMLElement; onMove$: QRL<(to: number) => void> }

/** One picture over the whole screen; buttons, arrow keys and swipes go to the next. `at` is its place on the page; onMove$ asks for another, -1 to close. */
export const PhotoViewer = component$<Props>(({ pictures, first, total, name, at, opener, onMove$ }) => {
	const dialog = useSignal<HTMLDialogElement>();
	const closer = useSignal<HTMLButtonElement>();
	const from = useSignal<number[]>();
	const step = $((by: number) => {
		const to = at + by;
		if (to >= 0 && to < pictures.length) return onMove$(to);
	});
	const close = $(() => {
		closeModalDialog(dialog.value, opener);
		return onMove$(-1);
	});
	// document-ready: a dialog that is not open yet has no box, so the default (on visible) would never run.
	useVisibleTask$(({ cleanup }) => {
		const el = dialog.value;
		if (!el) return;
		const release = openModalDialog(el, closer.value);
		const { overflow } = document.documentElement.style;
		document.documentElement.style.overflow = 'hidden';
		cleanup(() => { release(); document.documentElement.style.overflow = overflow; });
	}, { strategy: 'document-ready' });
	const p = pictures[at]!;
	const n = first + at;
	return (
		<dialog ref={dialog} class="sr-view" aria-label={`${name}, pictures`} onClose$={(_, d: HTMLDialogElement) => { if (!d.open) return close(); }}
			onKeyDown$={(e) => (e.key === 'ArrowRight' ? step(1) : e.key === 'ArrowLeft' ? step(-1) : undefined)}
			onTouchStart$={(e) => { from.value = e.touches.length === 1 ? [e.touches[0]!.clientX, e.touches[0]!.clientY] : undefined; }}
			onTouchEnd$={(e) => {
				const a = from.value, b = e.changedTouches[0];
				from.value = undefined;
				if (!a || !b || (window.visualViewport?.scale ?? 1) > 1.01) return;
				const x = b.clientX - a[0]!;
				if (Math.abs(x) > 50 && Math.abs(x) > 2 * Math.abs(b.clientY - a[1]!)) return step(x < 0 ? 1 : -1);
			}}>
			<figure>
				<div class="sr-view-stage">
					<img key={p.path} src={pictureUrl(p.path, 'xl')} srcset={pictureSrcset(p, 'xxl')} sizes="100vw" width={p.width ?? undefined} height={p.height ?? undefined}
						alt={p.alt || `${name}, picture ${n} of ${total}`} />
					{/* The neighbours load unseen, so that a step is instant. */}
					{[pictures[at + 1], pictures[at - 1]].map((x) => x && <img key={`near ${x.path}`} class="sr-view-near" src={pictureUrl(x.path, 'xl')} srcset={pictureSrcset(x, 'xxl')} sizes="100vw" width={x.width ?? undefined} height={x.height ?? undefined} alt="" />)}
				</div>
				<figcaption>
					{p.alt}
					{p.product && <Link class="sr-view-buy" href={productPath(p.product.slug)}>In the shop: {p.product.name}<span aria-hidden="true"> →</span></Link>}
				</figcaption>
			</figure>
			<span class="sr-view-count" aria-live="polite">{n} of {total}</span>
			{/* Both stay at the first and last picture, so focus never loses its control. */}
			<button type="button" class="sr-view-prev" aria-label="Previous picture" aria-disabled={at === 0} onClick$={() => step(-1)}>
				<svg aria-hidden="true" width="24" height="24" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" d="M15 19l-7-7 7-7" /></svg>
			</button>
			<button type="button" class="sr-view-next" aria-label="Next picture" aria-disabled={at === pictures.length - 1} onClick$={() => step(1)}>
				<svg aria-hidden="true" width="24" height="24" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24"><path stroke-linecap="round" stroke-linejoin="round" d="M9 5l7 7-7 7" /></svg>
			</button>
			<button ref={closer} type="button" class="sr-view-close" aria-label="Close" onClick$={close}>
				<svg aria-hidden="true" width="24" height="24" fill="none" stroke="currentColor" stroke-width="2" viewBox="0 0 24 24"><path stroke-linecap="round" d="M6 6l12 12M18 6L6 18" /></svg>
			</button>
		</dialog>
	);
});
