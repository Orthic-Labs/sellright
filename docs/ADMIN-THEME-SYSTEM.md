# How the admin looks

The standard look is **Neutral**: greys and near-black, light or dark after the computer's setting. Everyone changes it for themselves under
**Appearance** (top bar, account menu, or `Ctrl K` and "appearance"):

| Choice | Values |
|---|---|
| Light or dark | light, dark, automatic |
| Color | the palette's own, the site's own (`primary` of the store's branding), five ready ones, or any |
| Background | Neutral, Graphite, Porcelain, Carbon, Vermillion |
| Sidebar | like the page, or dark |

## Where it lives

- `packages/admin/src/theme-tokens.css`: the palettes, CSS variables as RGB channels per `data-theme`, with a `.dark` block each. `data-sidebar="match"`
  points the sidebar's variables at the page's.
- `packages/admin/src/index.css`: maps the variables to Tailwind colors. `bg-accent` is the fill, `text-accent`, `border-accent` and `ring-accent` use
  `--accent-text`, which reads on every surface. Text on the fill is `text-accent-on`, never `text-white`.
- `packages/admin/src/lib/look.ts`: what a look is, how it is read and stored, and the variables that a chosen color sets.
- `packages/admin/src/theme.tsx`: the Appearance panel.
- `packages/admin/public/look.js`: sets the look before the first paint. It is a file because the admin's security policy refuses scripts inside the page.

The browser keeps the look in `localStorage` (`sr-theme`, `sr-mode`, `sr-accent`, `sr-sidebar`, `sr-accent-vars`). The store keeps it per person as
the preference `admin.look`; after sign-in that one wins, unless something was picked in the meantime.

## Adding a palette

Add its light and dark block to `theme-tokens.css` and a row to `THEMES` in `look.ts`. `look.test.ts` checks the contrast of all of them (4.5:1 for text).
