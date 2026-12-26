import { Suspense, lazy } from 'react';
import { Navigate, Outlet, Route, Routes } from 'react-router-dom';
import { useAuth } from './auth';
import Layout from './components/Layout';
import { PaletteWaiting } from './components/PaletteWaiting';
import { ServerUnavailable } from './components/ServerUnavailable';
import { Loading } from './components/ui';
import { useInstallStatus } from './lib/install-status';

const Login = lazy(() => import('./pages/Login'));
// Signed-in sessions never render Login; the palette mounts after sign-in. Both stay out of the entry chunk.
const CommandPalette = lazy(() => import('./components/CommandPalette').then((m) => ({ default: m.CommandPalette })));
const Setup = lazy(() => import('./pages/Setup'));
const AcceptInvite = lazy(() => import('./pages/AcceptInvite'));

// Route pages load on first visit, not in the first bundle (#362); only the shell stays eager.
const EnrollSecondFactor = lazy(() => import('./pages/EnrollSecondFactor'));
const ReviewPasskeys = lazy(() => import('./pages/ReviewPasskeys'));
const ForgotPassword = lazy(() => import('./pages/ForgotPassword'));
const ResetPassword = lazy(() => import('./pages/ResetPassword'));
const Onboarding = lazy(() => import('./pages/Onboarding'));
const Dashboard = lazy(() => import('./pages/Dashboard'));
const Orders = lazy(() => import('./pages/Orders'));
const OrderDetail = lazy(() => import('./pages/OrderDetail'));
const Subscriptions = lazy(() => import('./pages/Subscriptions'));
const Products = lazy(() => import('./pages/Products'));
const ProductDetail = lazy(() => import('./pages/ProductDetail'));
const ProductCreate = lazy(() => import('./pages/ProductCreate'));
const Collections = lazy(() => import('./pages/Collections'));
const CollectionDetail = lazy(() => import('./pages/CollectionDetail'));
const Inventory = lazy(() => import('./pages/Inventory'));
const Warehouse = lazy(() => import('./pages/Warehouse'));
const Customers = lazy(() => import('./pages/Customers'));
const CustomerDetail = lazy(() => import('./pages/CustomerDetail'));
const DraftOrder = lazy(() => import('./pages/DraftOrder'));
const ImportTracking = lazy(() => import('./pages/ImportTracking'));
const TrackingGrid = lazy(() => import('./pages/TrackingGrid'));
const OrderExport = lazy(() => import('./pages/OrderExport'));
const SheerIdSettings = lazy(() => import('./pages/SheerIdSettings'));
const BulkStock = lazy(() => import('./pages/BulkStock'));
const AccountCredit = lazy(() => import('./pages/AccountCredit'));
const AbandonedCarts = lazy(() => import('./pages/AbandonedCarts'));
const Affiliates = lazy(() => import('./pages/Affiliates'));
const AffiliateDetail = lazy(() => import('./pages/AffiliateDetail'));
const Discounts = lazy(() => import('./pages/Discounts'));
const DiscountEditor = lazy(() => import('./pages/Discounts').then((m) => ({ default: m.DiscountEditor })));
const Marketing = lazy(() => import('./pages/Marketing'));
const Blog = lazy(() => import('./pages/Blog'));
const Reports = lazy(() => import('./pages/Reports'));
const Waitlist = lazy(() => import('./pages/Waitlist'));
const Seo = lazy(() => import('./pages/Seo'));
const Activity = lazy(() => import('./pages/Activity'));
const SettingsPage = lazy(() => import('./pages/Settings'));
const PaymentsSettings = lazy(() => import('./pages/PaymentsSettings'));
const EmailSettings = lazy(() => import('./pages/EmailSettings'));
const StorageSettings = lazy(() => import('./pages/StorageSettings'));
const CloudflareSettings = lazy(() => import('./pages/CloudflareSettings'));
const Returns = lazy(() => import('./pages/Returns'));
const GiftCards = lazy(() => import('./pages/GiftCards'));
const Loyalty = lazy(() => import('./pages/Loyalty'));
const Reviews = lazy(() => import('./pages/Reviews'));
const Webhooks = lazy(() => import('./pages/Webhooks'));
const Locations = lazy(() => import('./pages/Locations'));
const TaxZones = lazy(() => import('./pages/TaxZones'));
const CurrencyRates = lazy(() => import('./pages/CurrencyRates'));
const Staff = lazy(() => import('./pages/Staff'));
const Handoff = lazy(() => import('./pages/Handoff'));
const SavedAccounts = lazy(() => import('./pages/SavedAccounts'));

function Starting() {
  return <div className="h-full grid place-items-center"><Loading label="Starting up" /></div>;
}

/** The signed-in part. `bare`: a page that takes the whole window, without the menu. */
function Protected({ bare = false }: { bare?: boolean }) {
  const { loading, me, unavailable, refresh } = useAuth();
  if (loading) return <Starting />;
  if (!me && unavailable) return <ServerUnavailable onRetry={() => { void refresh(); }} />;
  if (!me) return <Navigate to="/login" replace />;
  // P1b: policy requires 2FA and none is enrolled — the API only lets this session enrol, so the whole app is
  // replaced by the enrolment screen until it is done.
  if (me.totpEnrollmentRequired) return <EnrollSecondFactor />;
  // #333 review: after a password reset, confirm which passkeys to keep (the API allows nothing else until then).
  if (me.passkeyReviewRequired) return <ReviewPasskeys />;
  if (bare) return <Suspense fallback={<Starting />}><Outlet /></Suspense>;
  return (
    <>
      <Layout />
      {/* Global command palette — mounted outside Layout so it overlays
          everything and uses the same router context. */}
      <Suspense fallback={<PaletteWaiting />}><CommandPalette /></Suspense>
    </>
  );
}

/**
 * While nobody owns the installation, every route shows only the claim screen; it takes a positive "unclaimed" answer.
 * The question is asked once per load, so Setup reloads the page after a claim. A signed-in session proves an owner
 * exists, so an outage of this one request does not stand in its way.
 */
export default function App() {
  const { status, retry } = useInstallStatus();
  const { loading, me, unavailable, refresh } = useAuth();
  if (status === 'checking' || (status === 'unavailable' && loading)) return <Starting />;
  if (status === 'unavailable' && !me) return <ServerUnavailable onRetry={() => { retry(); void refresh(); }} />;
  if (status === 'unclaimed') {
    return (
      <Routes>
        <Route path="*" element={<Setup />} />
      </Routes>
    );
  }
  return (
    <Routes>
      <Route path="/login" element={unavailable && !me && !loading ? <ServerUnavailable onRetry={() => { void refresh(); }} /> : <Login />} />
      <Route path="/setup" element={<Setup claimed />} />
      <Route path="/accept-invite" element={<AcceptInvite />} />
      <Route path="/forgot-password" element={<ForgotPassword />} />
      <Route path="/reset-password" element={<ResetPassword />} />
      <Route path="/handoff" element={<Handoff />} />
      <Route element={<Protected bare />}>
        <Route path="/onboarding" element={<Onboarding />} />
      </Route>
      <Route element={<Protected />}>
        <Route path="/" element={<Dashboard />} />
        <Route path="/orders" element={<Orders />} />
        <Route path="/orders/new" element={<DraftOrder />} />
        <Route path="/orders/import-tracking" element={<ImportTracking />} />
        <Route path="/orders/tracking-grid" element={<TrackingGrid />} />
        <Route path="/fulfilment/upload" element={<ImportTracking />} />
        <Route path="/fulfilment/manual" element={<TrackingGrid />} />
        <Route path="/fulfilment/export" element={<OrderExport />} />
        <Route path="/orders/:code" element={<OrderDetail />} />
        <Route path="/subscriptions" element={<Subscriptions />} />
        <Route path="/abandoned-carts" element={<AbandonedCarts />} />
        <Route path="/affiliates" element={<Affiliates />} />
        <Route path="/affiliates/:id" element={<AffiliateDetail />} />
        <Route path="/products" element={<Products />} />
        <Route path="/products/new" element={<ProductCreate />} />
        <Route path="/products/:id" element={<ProductDetail />} />
        <Route path="/collections" element={<Collections />} />
        <Route path="/collections/:id" element={<CollectionDetail />} />
        <Route path="/inventory" element={<Inventory />} />
        <Route path="/warehouse" element={<Warehouse />} />
        <Route path="/bulk-stock" element={<BulkStock />} />
        <Route path="/customers" element={<Customers />} />
        <Route path="/customers/:id" element={<CustomerDetail />} />
        <Route path="/discounts" element={<Discounts />} />
        <Route path="/discounts/new" element={<DiscountEditor />} />
        <Route path="/discounts/:id" element={<DiscountEditor />} />
        <Route path="/marketing" element={<Marketing />} />
        <Route path="/blog" element={<Blog />} />
        <Route path="/reports" element={<Reports />} />
        <Route path="/waitlist" element={<Waitlist />} />
        <Route path="/activity" element={<Activity />} />
        <Route path="/returns" element={<Returns />} />
        <Route path="/gift-cards" element={<GiftCards />} />
        <Route path="/account-credit" element={<AccountCredit />} />
        <Route path="/loyalty" element={<Loyalty />} />
        <Route path="/reviews" element={<Reviews />} />
        <Route path="/locations" element={<Locations />} />
        <Route path="/tax-zones" element={<TaxZones />} />
        <Route path="/currency-rates" element={<CurrencyRates />} />
        <Route path="/webhooks" element={<Webhooks />} />
        <Route path="/staff" element={<Staff />} />
        <Route path="/settings" element={<SettingsPage />} />
        <Route path="/settings/payments" element={<PaymentsSettings />} />
        <Route path="/settings/email" element={<EmailSettings />} />
        <Route path="/settings/storage" element={<StorageSettings />} />
        <Route path="/settings/cloudflare" element={<CloudflareSettings />} />
        <Route path="/settings/sheerid" element={<SheerIdSettings />} />
        <Route path="/settings/seo" element={<Seo />} />
        <Route path="/settings/taxes" element={<Navigate to="/tax-zones" replace />} />
        <Route path="/settings/team" element={<Navigate to="/staff" replace />} />
        <Route path="/settings/:section" element={<SettingsPage />} />
        <Route path="/accounts" element={<SavedAccounts />} />
      </Route>
      <Route path="*" element={<Navigate to="/" replace />} />
    </Routes>
  );
}
