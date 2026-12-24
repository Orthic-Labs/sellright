import { StrictMode, Suspense } from 'react';
import { createRoot } from 'react-dom/client';
import { BrowserRouter } from 'react-router-dom';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { retryRead } from './lib/query-retry';
import './index.css';
import './redesign/redesign.css';
import { AuthProvider } from './auth';
import { Loading } from './components/ui';
import { ToastProvider } from './components/Toast';

// QA-only a11y helper (ra-014). Side-effect import: attaches
// window.__runA11yAudit() so a devtools session (or future Playwright suite)
// can run an axe-core pass against the live DOM. Vite strips this in
// production builds because the conditional is statically evaluated.
// eslint-disable-next-line @typescript-eslint/no-explicit-any
if ((import.meta as any).env?.MODE === 'qa') {
  void import('./qa-a11y.js');
}
import App from './App';
import { AppErrorBoundary } from './components/ErrorBoundary';

const qc = new QueryClient({ defaultOptions: { queries: { retry: retryRead, refetchOnWindowFocus: false, staleTime: 15_000 } } });

// Sub-path mount (the isolated demo hosts this SPA at /admin, since / and
// most of its own top-level paths — /shop, /products, /collections, /blog —
// belong to the generic Qwik storefront there; see deploy/demo/README.md and
// engine/internal/demo). basename covers every <Link>/<NavLink>/navigate()
// call in this app automatically — there is no equivalent hardcoded-href
// landmine here the way there is in the storefront's codebase. Empty for
// every normal deployment, so BrowserRouter keeps mounting at '/'.
const basename = (import.meta.env.VITE_ADMIN_BASE_PATH as string | undefined)?.replace(/\/+$/, '') || undefined;

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <QueryClientProvider client={qc}>
      <AuthProvider>
        <BrowserRouter basename={basename}>
          <ToastProvider>
            {/* Root boundary — last-resort catch-all. Any error not isolated by
                a section boundary surfaces here so the user still sees the
                chrome (header, nav) and a Reload button instead of a blank tab. */}
            <AppErrorBoundary>
              {/* V47: first-run / enrolment screens are lazy chunks; Suspense covers the ones outside Layout. */}
              <Suspense fallback={<div className="h-full grid place-items-center"><Loading label="Loading" /></div>}>
                <App />
              </Suspense>
            </AppErrorBoundary>
          </ToastProvider>
        </BrowserRouter>
      </AuthProvider>
    </QueryClientProvider>
  </StrictMode>,
);
