import { $, component$, useSignal } from '@qwik.dev/core';
import { PhotoViewer } from './PhotoViewer';
import { pictureSrcset, pictureUrl, ratio, type Picture } from './picture';

/** Rows of equal height that keep every picture's shape. Each picture is a link to its large version, which works without scripts. */
export const PhotoGrid = component$<{ pictures: Picture[]; first: number; total: number; name: string }>(({ pictures, first, total, name }) => {
	const open = useSignal(-1);
	const opener = useSignal<HTMLElement>();
	const show = $((e: MouseEvent, link: HTMLAnchorElement) => {
		if (e.ctrlKey || e.metaKey || e.shiftKey) { window.open(link.href, '_blank', 'noopener'); return; }
		opener.value = link;
		open.value = Number(link.dataset.at);
	});
	return (
		<>
			<ul class="sr-gal-grid">
				{pictures.map((p, i) => (
					<li key={p.path} style={{ '--r': ratio(p).toFixed(3) }}>
						<a href={pictureUrl(p.path, 'xxl')} data-at={i} preventdefault:click onClick$={show}>
							<img src={pictureUrl(p.path, 'small')} srcset={pictureSrcset(p, 'medium')} sizes={`(max-width: 699px) ${ratio(p) > 1 ? 60 : 35}vw, ${Math.round(ratio(p) * 320)}px`}
								width={p.width ?? 3} height={p.height ?? 2} alt={p.alt || `${name}, picture ${first + i} of ${total}`}
								loading={i < 8 ? 'eager' : 'lazy'} fetchPriority={i === 0 ? 'high' : 'auto'} decoding="async" />
						</a>
					</li>
				))}
			</ul>
			{open.value >= 0 && <PhotoViewer pictures={pictures} first={first} total={total} name={name} at={open.value} opener={opener.value} onMove$={(to) => { open.value = to; }} />}
		</>
	);
});
