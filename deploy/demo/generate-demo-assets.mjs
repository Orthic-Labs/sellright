// Generates the shared, synthetic demo-catalog product photography referenced
// by engine/internal/demo/provision.go (`demo-seed/<slug>.webp`, one file per seeded product,
// shared across every visitor tenant — never per-visitor). The repo's
// pre-commit hook blocks committing .jpg/.png/.webp and per project policy
// generated media is never committed, so these are rendered on disk at
// runtime instead of shipping as binaries in the repo.
//
// Deterministic: flat background + a centered SVG label, no randomness, no
// network calls. Idempotent: `sellright-engine demo` runs it at start when a
// picture is missing (a restart should not repaint files a
// prior boot already produced) AND safe if two processes race to create the
// same file. Idempotency and race-safety both come from a single exclusive
// write (`wx`) with EEXIST caught and treated as "already there" — there is
// deliberately no separate existsSync-then-write check (that would be a
// TOCTOU race; CodeQL js/file-system-race flags exactly that pattern, and
// flags it purely from a check and a write sharing a path, regardless of
// what flag the write itself uses — so the check has to not exist at all,
// not just be made harmless).
//
// Uses the storefront's sharp; without it nothing is drawn and the built-in icons show.

import { mkdir, readdir, writeFile } from 'node:fs/promises';
import { resolve } from 'node:path';
import { createRequire } from 'node:module';

let sharp = null;
try {
  const require = createRequire(new URL('../../packages/storefront/package.json', import.meta.url));
  sharp = require('sharp');
} catch {
  // Not installed in this environment — ensureDemoSeedAssets becomes a no-op.
}

/** True when the storefront's sharp dependency was resolvable — gates both
 *  ensureDemoSeedAssets' actual rendering and the pixel-output assertions in
 *  generate-demo-assets.test.mjs. */
export const sharpAvailable = sharp !== null;

// Mirrors the product list in engine/internal/demo/provision.go (`seedProducts`) — keep
// slugs/names/colors in sync if that list ever changes.
export const DEMO_SEED_PRODUCTS = [
  { slug: 'studio-notebook', name: 'Studio Notebook', bg: '#3f4a3d' },
  { slug: 'everyday-tote', name: 'Everyday Tote', bg: '#4a4438' },
  { slug: 'stoneware-cup', name: 'Stoneware Cup', bg: '#3d4348' },
  { slug: 'desk-tray', name: 'Desk Tray', bg: '#4a3a3d' },
];

// Mirrors `seedGalleries` in engine/internal/demo/portfolio.go: portfolio-<slug>-<n>.webp, every third one upright.
// Colours: sky from top to horizon, the nearest ridge, and the light.
export const DEMO_SEED_GALLERIES = [
  { slug: 'first-light', pictures: 6, sky: ['#28365e', '#e79b7f', '#fbd9a5'], ridge: '#1d2338', light: '#fff1cf' },
  { slug: 'dunes', pictures: 6, sky: ['#c9794b', '#eeb676', '#f9dfae'], ridge: '#74371f', light: '#fff6dc', smooth: true },
  { slug: 'open-water', pictures: 6, sky: ['#1f4a63', '#6ea6b4', '#dbe7de'], ridge: '#0f2f40', light: '#ffffff', water: true },
  { slug: 'nightfall', pictures: 6, sky: ['#070a1c', '#1b2450', '#4c4a83'], ridge: '#04050d', light: '#f1f0ff', stars: true },
  { slug: 'field-notes-2026-05-03', pictures: 3, sky: ['#6f8f7a', '#b9c79c', '#eee6bf'], ridge: '#22382c', light: '#fffbe0' },
  { slug: 'field-notes-2026-04-12', pictures: 3, sky: ['#7d8795', '#b6bcc2', '#e3e1dc'], ridge: '#2b3038', light: '#ffffff' },
];

const WIDTH = 1000;
const HEIGHT = 1250;

function labelOverlay(width, height, label) {
  const fontSize = Math.round(width / 9);
  const escaped = label.replace(/&/g, '&amp;').replace(/</g, '&lt;');
  return Buffer.from(
    `<svg width="${width}" height="${height}" xmlns="http://www.w3.org/2000/svg">
      <text x="50%" y="50%" font-family="Helvetica, Arial, sans-serif" font-weight="600"
        font-size="${fontSize}" fill="#ffffff" fill-opacity="0.32"
        text-anchor="middle" dominant-baseline="middle">${escaped}</text>
    </svg>`,
  );
}

/** A small seeded generator, so that a picture is the same on every machine. */
function random(seed) {
  let a = seed >>> 0;
  return () => {
    a = (a + 0x6d2b79f5) | 0;
    let t = Math.imul(a ^ (a >>> 15), 1 | a);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 4294967296;
  };
}

const mix = (a, b, t) => '#' + [1, 3, 5].map((i) => Math.round(parseInt(a.slice(i, i + 2), 16) * (1 - t) + parseInt(b.slice(i, i + 2), 16) * t).toString(16).padStart(2, '0')).join('');

/** One landscape: a sky, a sun or moon, and ridges, or a sea, that darken towards the viewer. */
function landscape(g, n) {
  const [w, h] = n % 3 === 0 ? [1200, 1800] : [1800, 1200];
  const rnd = random([...g.slug].reduce((s, c) => Math.imul(s, 31) + c.charCodeAt(0), n * 7919));
  const horizon = h * (0.42 + rnd() * 0.2);
  const sun = { x: w * (0.15 + rnd() * 0.7), y: horizon * (0.35 + rnd() * 0.55), r: h * (0.03 + rnd() * 0.05) };
  const parts = [`<rect width="${w}" height="${h}" fill="url(#sky)"/>`, `<circle cx="${sun.x}" cy="${sun.y}" r="${sun.r * 7}" fill="url(#glow)"/>`];
  if (g.stars) for (let i = 0; i < 160; i++) parts.push(`<circle cx="${rnd() * w}" cy="${rnd() * horizon}" r="${0.8 + rnd() * 1.8}" fill="${g.light}" opacity="${0.3 + rnd() * 0.7}"/>`);
  parts.push(`<circle cx="${sun.x}" cy="${sun.y}" r="${sun.r}" fill="${g.light}"/>`);
  const layers = g.water ? 2 : 5;
  for (let l = 0; l < layers; l++) {
    const depth = (l + 1) / layers;
    const base = g.water ? horizon - h * 0.02 * (1 - l) : horizon + (h - horizon) * (l / layers) * 0.95;
    const waves = Array.from({ length: g.smooth ? 3 : 6 }, (_, i) => ({ f: (i + 1) * (0.6 + rnd()), a: (h * (g.water ? 0.035 : 0.09)) / (i + 1), p: rnd() * 6.283 }));
    const points = [];
    for (let x = 0; x <= w; x += 6) {
      const y = waves.reduce((s, v) => { const k = Math.sin((x / w) * 6.283 * v.f + v.p); return s - v.a * (g.smooth ? k : Math.abs(k)); }, base);
      points.push(`${x},${Math.min(y, g.water ? horizon : h).toFixed(1)}`);
    }
    parts.push(`<polygon points="0,${g.water ? horizon : h} ${points.join(' ')} ${w},${g.water ? horizon : h}" fill="${mix(g.sky[1], g.ridge, g.water ? 0.35 + depth * 0.3 : 0.15 + depth * 0.85)}"/>`);
  }
  if (g.water) {
    parts.push(`<rect y="${horizon}" width="${w}" height="${h - horizon}" fill="url(#sea)"/>`);
    for (let i = 0; i < 90; i++) {
      const t = rnd() ** 1.6;
      const y = horizon + 6 + t * (h - horizon);
      const wide = (20 + t * 260) * (0.4 + rnd());
      parts.push(`<rect x="${sun.x + (rnd() - 0.5) * (60 + t * w * 0.5) - wide / 2}" y="${y}" width="${wide}" height="${1.5 + t * 6}" rx="3" fill="${g.light}" opacity="${0.08 + rnd() * 0.3}"/>`);
    }
  }
  return Buffer.from(`<svg width="${w}" height="${h}" xmlns="http://www.w3.org/2000/svg"><defs>
    <linearGradient id="sky" x1="0" y1="0" x2="0" y2="${horizon / h}"><stop offset="0" stop-color="${g.sky[0]}"/><stop offset=".65" stop-color="${g.sky[1]}"/><stop offset="1" stop-color="${g.sky[2]}"/></linearGradient>
    <linearGradient id="sea" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="${g.sky[1]}"/><stop offset="1" stop-color="${g.ridge}"/></linearGradient>
    <radialGradient id="glow"><stop offset="0" stop-color="${g.light}" stop-opacity=".55"/><stop offset="1" stop-color="${g.light}" stop-opacity="0"/></radialGradient>
    </defs>${parts.join('')}</svg>`);
}

/** Renders demo-seed/<slug>.webp for every seeded product and gallery picture into `assetDir` if
 *  missing. Non-fatal by design at the call site — a rendering failure
 *  should not prevent the demo API from serving traffic; it just means the
 *  built-in icon placeholder shows until the next successful boot. */
export async function ensureDemoSeedAssets(assetDir) {
  if (!sharp) return [];
  const dir = resolve(assetDir, 'demo-seed');
  await mkdir(dir, { recursive: true });
  const written = [];
  const pictures = [
    ...DEMO_SEED_PRODUCTS.map(({ slug, name, bg }) => [slug, () => sharp({ create: { width: WIDTH, height: HEIGHT, channels: 3, background: bg } })
      .composite([{ input: labelOverlay(WIDTH, HEIGHT, name) }])]),
    ...DEMO_SEED_GALLERIES.flatMap((g) => Array.from({ length: g.pictures }, (_, i) => [`portfolio-${g.slug}-${i + 1}`, () => sharp(landscape(g, i + 1))])),
  ];
  const there = new Set(await readdir(dir)); // spares drawing them again; the exclusive write below is what protects a file
  for (const [slug, draw] of pictures) {
    if (there.has(`${slug}.webp`)) continue;
    const dest = resolve(dir, `${slug}.webp`);
    const buffer = await draw().webp({ quality: 82 }).toBuffer();
    try {
      // Exclusive create — throws EEXIST instead of silently overwriting, so
      // a file from a prior boot (or a concurrently racing one) is left
      // alone rather than clobbered or partially rewritten.
      await writeFile(dest, buffer, { flag: 'wx' });
      written.push(dest);
    } catch (error) {
      if (error?.code !== 'EEXIST') throw error;
    }
  }
  return written;
}

// Runnable standalone: `node generate-demo-assets.mjs <assetDir>` (used by
// the test suite and available for manual/CI regeneration).
if (import.meta.url === `file://${process.argv[1]}`) {
  const assetDir = process.argv[2];
  if (!assetDir) {
    console.error('Usage: node generate-demo-assets.mjs <assetDir>');
    process.exit(1);
  }
  if (!sharpAvailable) {
    console.error('generate-demo-assets: sharp is not installed (packages/storefront/node_modules) — nothing to do.');
    process.exit(1);
  }
  const written = await ensureDemoSeedAssets(assetDir);
  console.log(`generate-demo-assets: wrote ${written.length} file(s) (skipped existing) under ${resolve(assetDir, 'demo-seed')}`);
}
