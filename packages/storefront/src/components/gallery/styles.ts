export const GALLERY_STYLES = `
.sr-gal { max-width: 1600px; margin: 0 auto; padding: 3rem 1rem 5rem; }
.sr-gal h1 { font-size: clamp(1.75rem, 4vw, 2.75rem); font-weight: 600; line-height: 1.15; margin: 0 0 .5rem; }
.sr-gal-head { margin-bottom: 2rem; }
.sr-gal-up { display: inline-block; padding: .5rem 0; margin-bottom: .25rem; text-decoration: underline; text-underline-offset: 3px; }
.sr-gal-text { max-width: 42rem; white-space: pre-line; }
.sr-gal-count { color: var(--color-text-muted, #6b6b6b); font-size: .875rem; }
.sr-gal-tiles { list-style: none; margin: 0 0 2.5rem; padding: 0; display: grid; gap: 1.5rem 1rem; grid-template-columns: repeat(auto-fill, minmax(min(100%, 280px), 1fr)); }
.sr-gal-tiles a { display: block; color: inherit; text-decoration: none; }
.sr-gal-tiles a:hover .sr-gal-name { text-decoration: underline; text-underline-offset: 3px; }
.sr-gal-cover { display: block; aspect-ratio: 3 / 2; overflow: hidden; background: var(--color-image-bg, #eee); margin-bottom: .625rem; }
.sr-gal-cover img { width: 100%; height: 100%; object-fit: cover; display: block; }
.sr-gal-name { display: block; font-size: 1.0625rem; font-weight: 600; line-height: 1.3; }
.sr-gal-grid { --row: 150px; list-style: none; margin: 0; padding: 0; display: flex; flex-wrap: wrap; gap: 6px; }
.sr-gal-grid::after { content: ''; flex-grow: 1000; }
.sr-gal-grid li { flex: var(--r) 1 calc(var(--r) * var(--row)); aspect-ratio: var(--r); background: var(--color-image-bg, #eee); }
.sr-gal-grid a { display: block; width: 100%; height: 100%; }
.sr-gal-grid img { width: 100%; height: 100%; object-fit: cover; display: block; }
@media (min-width: 700px) { .sr-gal { padding-inline: 2rem; } .sr-gal-grid { --row: 240px; gap: 8px; } }
.sr-gal a:focus-visible, .sr-view button:focus-visible { outline: 3px solid var(--color-accent); outline-offset: 2px; }
.sr-gal-pages { margin-top: 2.5rem; display: flex; align-items: center; justify-content: space-between; gap: 1rem; }
.sr-view { position: fixed; inset: 0; width: 100%; height: 100%; max-width: none; max-height: none; margin: 0; padding: 0; border: 0; background: #0b0b0b; color: #fff; overflow: hidden; }
.sr-view::backdrop { background: #0b0b0b; }
.sr-view figure { margin: 0; height: 100%; display: flex; flex-direction: column; }
.sr-view-stage { flex: 1; min-height: 0; padding: 56px 8px 8px; display: flex; align-items: center; justify-content: center; touch-action: pan-y pinch-zoom; }
.sr-view-stage img { max-width: 100%; max-height: 100%; width: auto; height: auto; object-fit: contain; }
.sr-view-stage .sr-view-near { display: none; }
.sr-view figcaption { padding: 8px 16px max(16px, env(safe-area-inset-bottom)); min-height: 44px; text-align: center; font-size: .875rem; line-height: 1.4; }
.sr-view button { position: absolute; width: 48px; height: 48px; display: flex; align-items: center; justify-content: center; border: 0; border-radius: 50%; background: rgba(20,20,20,.7); color: #fff; cursor: pointer; }
.sr-view button[aria-disabled=true] { opacity: .35; cursor: default; }
.sr-view-close { top: 4px; right: 4px; }
.sr-view-prev { left: 4px; top: calc(50% - 24px); }
.sr-view-next { right: 4px; top: calc(50% - 24px); }
.sr-view-buy { display: block; width: fit-content; min-height: 44px; margin: 0 auto; padding: 12px 8px; color: inherit; font-weight: 600; text-decoration: underline; text-underline-offset: 3px; }
.sr-view-count { position: absolute; top: 16px; left: 16px; font-size: .875rem; font-variant-numeric: tabular-nums; }
@media (min-width: 700px) { .sr-view-stage { padding-inline: 64px; } }
`;

export const HOME_STYLES = `
.sr-home h1 { font-size: clamp(2.25rem, 7vw, 5rem); font-weight: 600; line-height: 1.05; letter-spacing: -.02em; margin: 0 0 .75rem; overflow-wrap: anywhere; }
.sr-home-open { position: relative; display: flex; align-items: flex-end; min-height: min(82svh, 900px); background: #0b0b0b; color: #fff; overflow: hidden; }
.sr-home-open > img { position: absolute; inset: 0; width: 100%; height: 100%; object-fit: cover; }
.sr-home-open > div { position: relative; width: 100%; padding: 8rem 1rem 2rem; background: linear-gradient(to top, rgba(0,0,0,.8), rgba(0,0,0,.5) 55%, transparent); }
.sr-home-open .sr-gal-text { font-size: 1.125rem; }
.sr-home-link { display: inline-block; margin-top: 1rem; padding: .75rem 0; color: inherit; font-weight: 600; text-decoration: underline; text-underline-offset: 5px; }
/* The last row fills the width, however many are left for it: wallSizes() counts the same way. */
.sr-home-wall { --in-row: 2; list-style: none; margin: 0; padding: 4px; display: flex; flex-wrap: wrap; gap: 4px; }
.sr-home-wall li { flex: 1 1 calc(100% / var(--in-row) - 4px); min-width: 0; height: calc(150vw / var(--in-row)); background: #0b0b0b; }
.sr-home-wall a { position: relative; display: block; height: 100%; overflow: hidden; color: #fff; text-decoration: none; }
.sr-home-wall img { width: 100%; height: 100%; object-fit: cover; display: block; }
.sr-home-wall span { position: absolute; inset: auto 0 0; padding: 3rem .75rem .75rem; font-weight: 600; line-height: 1.3; overflow-wrap: anywhere; background: linear-gradient(to top, rgba(0,0,0,.8), rgba(0,0,0,.45) 50%, transparent); }
.sr-home-wall a:hover span, .sr-home-link:hover { text-decoration: underline; text-decoration-thickness: 2px; }
.sr-home-end { max-width: 1600px; margin: 0 auto; padding: 4rem 1rem 5rem; }
.sr-home-end h2 { font-size: clamp(1.75rem, 4vw, 2.75rem); font-weight: 600; line-height: 1.15; margin: 0; }
.sr-home-shop { padding-bottom: 0; }
.sr-home a:focus-visible { outline: 3px solid var(--color-accent); outline-offset: 2px; }
.sr-home-open a:focus-visible, .sr-home-wall a:focus-visible { outline-color: #fff; outline-offset: -5px; }
@media (min-width: 700px) {
	.sr-home-open > div { padding: 10rem 2rem 3rem; }
	.sr-home-wall { --in-row: 3; }
	.sr-home-end { padding-inline: 2rem; }
}
@media (min-width: 1100px) { .sr-home-wall { --in-row: 4; } }
`;
