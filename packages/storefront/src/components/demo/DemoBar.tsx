import { component$, useStyles$ } from '@qwik.dev/core';

/** Sits above the page, so the fixed header moves down by its height. */
const STYLES = `
.demo-bar { position: sticky; top: 0; z-index: 60; height: 44px; display: flex; align-items: center; justify-content: space-between; gap: 12px; padding: 0 16px; background: #173f34; color: #fff; font: 13px/1.2 system-ui, sans-serif; }
.demo-bar a { color: inherit; text-decoration: none; white-space: nowrap; }
.demo-bar ul { display: flex; gap: 4px; list-style: none; margin: 0; padding: 0; }
.demo-bar li a { display: flex; align-items: center; height: 32px; padding: 0 10px; border-radius: 4px; }
.demo-bar li a:hover { background: #ffffff26; }
.demo-bar li a[aria-current] { background: #fff; color: #173f34; font-weight: 600; }
.demo-bar > a { text-decoration: underline; text-underline-offset: 3px; }
.demo-bar a:focus-visible { outline: 2px solid #fff; outline-offset: 2px; }
.demo-bar + header { top: 44px; }
@media (max-width: 600px) { .demo-bar { padding: 0 8px; gap: 6px; font-size: 12px; } .demo-bar li a { padding: 0 7px; } }
`;

/** The hosted demo's own bar: what kind of site the visitor is trying, and the way to its admin. Plain links, answered by the demo's server. */
export const DemoBar = component$<{ portfolio: boolean; selling: boolean }>(({ portfolio, selling }) => {
	useStyles$(STYLES);
	const site = !portfolio ? 'shop' : selling ? 'prints' : 'portfolio';
	return (
		<nav class="demo-bar" aria-label="Demo">
			<ul>
				{([['shop', '/shop', 'Shop'], ['portfolio', '/', 'Portfolio'], ['prints', '/', 'Portfolio + prints']] as const).map(([key, path, label]) => (
					<li key={key}><a href={`${path}?site=${key}`} aria-current={site === key ? 'true' : undefined}>{label}</a></li>
				))}
			</ul>
			<a href="/admin">Admin</a>
		</nav>
	);
});
