import { component$, useStyles$ } from '@qwik.dev/core';
import { Link } from '@qwik.dev/router';
import { PhotoGrid } from './PhotoGrid';
import { galleryUrl, pictureSrcset, pictureUrl, privateUrl, wallSizes, type Picture } from './picture';
import { GALLERY_STYLES, HOME_STYLES } from './styles';

export interface Tile { slug: string; name: string; pictures: number; cover: Picture | null }
export interface GalleryView {
	slug: string; name: string; description: string | null; parent: { slug: string; name: string } | null;
	children: Tile[]; pictures: Picture[]; total: number; first: number; page: number; pages: number;
	/** Reached by its private link: the page names no other gallery. */
	privateKey?: string;
}

const count = (n: number) => `${n.toLocaleString('en-US')} ${n === 1 ? 'picture' : 'pictures'}`;

const Tiles = component$<{ tiles: Tile[] }>(({ tiles }) => (
	<ul class="sr-gal-tiles">
		{tiles.map((g, i) => (
			<li key={g.slug}>
				<Link href={galleryUrl(g.slug)} prefetch="js">
					<span class="sr-gal-cover">
						{/* The name below it says what it is. */}
						{g.cover && <img src={pictureUrl(g.cover.path, 'small')} srcset={pictureSrcset(g.cover, 'medium')} sizes="(max-width: 632px) 100vw, 420px"
							width={g.cover.width ?? 3} height={g.cover.height ?? 2} alt="" loading={i < 4 ? 'eager' : 'lazy'} fetchPriority={i === 0 ? 'high' : 'auto'} decoding="async" />}
					</span>
					<span class="sr-gal-name">{g.name}</span>
					<span class="sr-gal-count">{count(g.pictures)}</span>
				</Link>
			</li>
		))}
	</ul>
));

export const GalleryList = component$<{ galleries: Tile[] }>(({ galleries }) => {
	useStyles$(GALLERY_STYLES);
	return (
		<div class="sr-gal">
			<header class="sr-gal-head"><h1>Galleries</h1></header>
			{galleries.length ? <Tiles tiles={galleries} /> : <p>There are no pictures here yet.</p>}
		</div>
	);
});

/** The home page of a portfolio: the first gallery opens it across the whole width, the others follow as a wall. */
export const PortfolioHome = component$<{ name: string; tagline: string; galleries: Tile[]; selling: boolean }>(({ name, tagline, galleries, selling }) => {
	useStyles$(GALLERY_STYLES);
	useStyles$(HOME_STYLES);
	const [first, ...others] = galleries;
	const text = (
		<>
			<h1>{name}</h1>
			{tagline && <p class="sr-gal-text">{tagline}</p>}
		</>
	);
	return (
		<div class="sr-home">
			{first?.cover ? (
				<section class="sr-home-open">
					<img src={pictureUrl(first.cover.path, 'xl')} srcset={pictureSrcset(first.cover, 'xxl')} sizes="100vw"
						width={first.cover.width ?? 3} height={first.cover.height ?? 2} alt="" loading="eager" fetchPriority="high" />
					<div>
						{text}
						<Link class="sr-home-link" href={galleryUrl(first.slug)} prefetch="js">{first.name}<span aria-hidden="true"> →</span></Link>
					</div>
				</section>
			) : <header class="sr-gal sr-home-plain">{text}</header>}
			{others.length > 0 && (
				<ul class="sr-home-wall" aria-label="Galleries">
					{others.map((g, i) => (
						<li key={g.slug}>
							<Link href={galleryUrl(g.slug)} prefetch="js">
								{g.cover && <img src={pictureUrl(g.cover.path, 'small')} srcset={pictureSrcset(g.cover, 'xl')} sizes={wallSizes(g.cover, i, others.length)}
									width={g.cover.width ?? 3} height={g.cover.height ?? 2} alt="" loading={i < 2 ? 'eager' : 'lazy'} decoding="async" />}
								<span>{g.name}</span>
							</Link>
						</li>
					))}
				</ul>
			)}
			{selling && (
				<section class="sr-home-end sr-home-shop">
					<h2>Shop</h2>
					<Link class="sr-home-link" href="/shop/" prefetch="js">See what is for sale<span aria-hidden="true"> →</span></Link>
				</section>
			)}
			<section class="sr-home-end">
				<h2>Get in touch</h2>
				<Link class="sr-home-link" href="/contact/">Contact<span aria-hidden="true"> →</span></Link>
			</section>
		</div>
	);
});

export const GalleryPage = component$<{ gallery: GalleryView | null; byLink?: boolean }>(({ gallery: g, byLink }) => {
	useStyles$(GALLERY_STYLES);
	if (!g) {
		return (
			<div class="sr-gal">
				<h1>Gallery not found</h1>
				{byLink ? <p>This link does not work any more. Ask for a new one.</p> : <p><Link class="sr-gal-up" href="/galleries/">All galleries</Link></p>}
			</div>
		);
	}
	const url = (page: number) => (g.privateKey ? privateUrl(g.privateKey, page) : galleryUrl(g.slug, page));
	return (
		<div class="sr-gal">
			<header class="sr-gal-head">
				{!g.privateKey && <Link class="sr-gal-up" href={g.parent ? galleryUrl(g.parent.slug) : '/galleries/'}>{g.parent ? g.parent.name : 'All galleries'}</Link>}
				<h1>{g.name}</h1>
				{g.description && <p class="sr-gal-text">{g.description}</p>}
				{g.total > 0 && <p class="sr-gal-count">{count(g.total)}</p>}
			</header>
			{g.page === 1 && g.children.length > 0 && <Tiles tiles={g.children} />}
			{g.pictures.length > 0 && <PhotoGrid key={`${g.slug} ${g.page}`} pictures={g.pictures} first={g.first} total={g.total} name={g.name} />}
			{g.pages > 1 && (
				<nav class="sr-gal-pages" aria-label="Gallery pages">
					{g.page > 1 ? <Link href={url(g.page - 1)} rel="prev" class="btn-primary inline-flex w-auto px-6">Previous</Link> : <span />}
					<span>Page {g.page} of {g.pages}</span>
					{g.page < g.pages ? <Link href={url(g.page + 1)} rel="next" class="btn-primary inline-flex w-auto px-6">Next</Link> : <span />}
				</nav>
			)}
		</div>
	);
});
