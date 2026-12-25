import { component$, useStyles$ } from '@qwik.dev/core';
import { Link } from '@qwik.dev/router';
import { PhotoGrid } from './PhotoGrid';
import { galleryUrl, pictureSrcset, pictureUrl, type Picture } from './picture';
import { GALLERY_STYLES } from './styles';

export interface Tile { slug: string; name: string; pictures: number; cover: Picture | null }
export interface GalleryView {
	slug: string; name: string; description: string | null; parent: { slug: string; name: string } | null;
	children: Tile[]; pictures: Picture[]; total: number; first: number; page: number; pages: number;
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

/** The home page of a site that does not sell. */
export const PortfolioHome = component$<{ name: string; tagline: string; galleries: Tile[] }>(({ name, tagline, galleries }) => {
	useStyles$(GALLERY_STYLES);
	return (
		<div class="sr-gal">
			<header class="sr-gal-head">
				<h1>{name}</h1>
				{tagline && <p class="sr-gal-text">{tagline}</p>}
			</header>
			{galleries.length > 0 && <Tiles tiles={galleries} />}
		</div>
	);
});

export const GalleryPage = component$<{ gallery: GalleryView | null }>(({ gallery: g }) => {
	useStyles$(GALLERY_STYLES);
	if (!g) {
		return (
			<div class="sr-gal">
				<h1>Gallery not found</h1>
				<p><Link class="sr-gal-up" href="/galleries/">All galleries</Link></p>
			</div>
		);
	}
	return (
		<div class="sr-gal">
			<header class="sr-gal-head">
				<Link class="sr-gal-up" href={g.parent ? galleryUrl(g.parent.slug) : '/galleries/'}>{g.parent ? g.parent.name : 'All galleries'}</Link>
				<h1>{g.name}</h1>
				{g.description && <p class="sr-gal-text">{g.description}</p>}
				{g.total > 0 && <p class="sr-gal-count">{count(g.total)}</p>}
			</header>
			{g.page === 1 && g.children.length > 0 && <Tiles tiles={g.children} />}
			{g.pictures.length > 0 && <PhotoGrid key={`${g.slug} ${g.page}`} pictures={g.pictures} first={g.first} total={g.total} name={g.name} />}
			{g.pages > 1 && (
				<nav class="sr-gal-pages" aria-label="Gallery pages">
					{g.page > 1 ? <Link href={galleryUrl(g.slug, g.page - 1)} rel="prev" class="btn-primary inline-flex w-auto px-6">Previous</Link> : <span />}
					<span>Page {g.page} of {g.pages}</span>
					{g.page < g.pages ? <Link href={galleryUrl(g.slug, g.page + 1)} rel="next" class="btn-primary inline-flex w-auto px-6">Next</Link> : <span />}
				</nav>
			)}
		</div>
	);
});
