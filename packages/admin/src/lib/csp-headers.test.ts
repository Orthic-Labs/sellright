import { describe, expect, it } from 'vitest';
import { CSP_DEV, CSP_PROD, cspFor } from './csp';

/**
 * The admin ships a Content-Security-Policy both from the dev server (vite.config.ts) and in production, where the web server
 * in front of it sends CSP_PROD.
 */
const REQUIRED_DIRECTIVES = [
  "default-src 'self'",
  "frame-ancestors 'none'",
  "base-uri 'self'",
  "form-action 'self'",
  "object-src 'none'",
];

describe('admin SPA CSP (DISPATCH FE-7)', () => {
  it('prod CSP includes every required directive', () => {
    for (const d of REQUIRED_DIRECTIVES) {
      expect(CSP_PROD, `missing ${d} in prod CSP`).toContain(d);
    }
  });

  it('prod CSP keeps style-src relaxed for React component libs', () => {
    expect(CSP_PROD).toContain("style-src 'self' 'unsafe-inline'");
  });

  it('prod CSP does NOT relax script-src with unsafe-inline', () => {
    // The prod bundle is a built React SPA — no inline scripts in the
    // shipped output. If this trips, an inline <script> snuck into
    // index.html or a dep is requesting eval.
    expect(CSP_PROD).toContain("script-src 'self'");
    expect(CSP_PROD).not.toMatch(/script-src[^;]*'unsafe-inline'/);
  });

  it('prod CSP allows data: + https: image sources for previews + CDN', () => {
    expect(CSP_PROD).toContain("img-src 'self' data: https:");
  });

  it('dev CSP relaxes script-src so Vite HMR + index.html inline bootstrap work', () => {
    expect(CSP_DEV).toMatch(/script-src[^;]*'unsafe-inline'/);
    expect(CSP_DEV).toContain("connect-src 'self' https: ws: wss:");
  });

  it('qa mode serves the dev CSP — the dev server injects the inline react preamble (SR-13)', () => {
    // `pnpm qa:browser` runs `vite --mode qa` — still the DEV server, which
    // injects @vitejs/plugin-react's inline refresh preamble + the HMR
    // websocket client. Serving CSP_PROD here blocked the preamble and
    // rendered a blank page ("can't detect preamble"). This is the
    // config-level smoke guard for "QA mode renders nonblank content".
    expect(cspFor('qa')).toBe(CSP_DEV);
    expect(cspFor('qa')).toMatch(/script-src[^;]*'unsafe-inline'/);
    expect(cspFor('qa')).toContain('ws:');
  });

  it('non-dev-server modes keep the strict prod CSP (fail-closed)', () => {
    expect(cspFor('production')).toBe(CSP_PROD);
    expect(cspFor('staging')).toBe(CSP_PROD); // unknown mode → strict
  });

  it('dev and prod CSP differ (preview must serve prod)', () => {
    // Sanity: dev and prod differ on script-src — if preview accidentally
    // serves the dev CSP, prod parity testing is meaningless.
    expect(CSP_PROD).not.toBe(CSP_DEV);
  });
});
