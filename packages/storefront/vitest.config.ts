import { existsSync } from 'node:fs';
import { defineConfig } from 'vitest/config';
import { fileURLToPath } from 'node:url';
import tsconfigPaths from 'vite-tsconfig-paths';

/**
 * Consumer-contract tests for the SellRight migration: the REST client
 * surface, the server-authoritative cart service, and the NMI Collect.js
 * loader. These run with a mocked fetch — no network, no credentials.
 * The payment providers are covered by the engine's tests (engine/internal/gateway, payments, settlement).
 */
export default defineConfig({
  plugins: [tsconfigPaths()],
  resolve: {
    // The virtual brand-data module only exists inside the Vite build; unit tests see "no brand data" (today's defaults).
    alias: {
      // Exercise the checked-out client, even on a clean machine with no compiled dist.
      '@sellright/storefront-client': fileURLToPath(new URL(
        existsSync(new URL('./.compose-managed.json', import.meta.url))
          ? './vendor/storefront-client/src/index.ts'
          : '../storefront-client/src/index.ts',
        import.meta.url,
      )),
      'virtual:sellright-brand-data': fileURLToPath(new URL('./src/platform/brand-data/__stubs__/empty.ts', import.meta.url)),
    },
  },
  test: {
    environment: 'jsdom',
    // Missing-pin tests must still exercise an unconfigured store inside a branded checkout.
    env: { VITE_SELLRIGHT_STORE_SLUG: '' },
    include: ['src/**/*.test.ts'],
    // Node 26 defines its own Web Storage globals, which shadow jsdom's localStorage/sessionStorage in test workers.
    // Disable them so tests see the browser storage they run against; harmless on Node 24.
    execArgv: ['--no-experimental-webstorage'],
    testTimeout: 15000,
  },
});
