import { $, component$, useContext, useComputed$, useOnWindow, useSignal, useStyles$ } from '@qwik.dev/core';
import { useCart, cartBadgeCount } from '~/contexts/CartContext';
import { useCartToggle } from '~/platform/cart';
import { useLocation, Link, useNavigate } from '@qwik.dev/router';
import { APP_STATE, CUSTOMER_NOT_DEFINED_ID } from '~/constants';
import { useStoreIdentityLoader } from '~/routes/layout';
import { logout as logoutAccount } from '~/providers/shop/account/account';
import { isCheckoutPage } from '~/utils/route-helpers';
import { isPortfolio, sells } from '~/utils/selling';
import LogoImage from '~/media/logo.svg?jsx';
import { useLoginModalActions } from '~/contexts/LoginModalContext';
import { warmLoginModal, warmMenu } from '~/utils/warm-chunks';
import { HEADER_STYLES } from './header-styles';

export default component$(() => {
	useStyles$(HEADER_STYLES);
	const appState = useContext(APP_STATE);
	// WS-C: runtime identity (resolved per-request by the root layout's
	// routeLoader$ — callable from any component rendered for this route).
	const identity = useStoreIdentityLoader().value.identity;
	const selling = sells(identity);
	const location = useLocation();
	const isScrolledFallback = useSignal(false);
	const { openLoginModal } = useLoginModalActions();
	const nav = useNavigate();
	const userMenuRef = useSignal<Element>();

	const cart = useCart();
	const toggleCart = useCartToggle();
	// The cart store is reactive (useStore, single server-owned source of
	// truth — see CartContext.tsx) so this recomputes on every mutation
	// (add/update/remove/refresh) with no separate event listener or
	// qinit-from-storage bootstrap needed, unlike the retired local-cart mirror.
	// #394: the persisted count until the first cart read lands (no 0 flash), then the live lines.
	const totalQuantity = useComputed$(() => cartBadgeCount(cart));
	const isOnCheckoutPage = isCheckoutPage(location.url.toString());
	const isOnConfirmationPage = location.url.pathname.includes('/checkout/confirmation/');
	const isHomePage = location.url.pathname === '/';

	// T8: Fallback scroll for browsers without animation-timeline: scroll()
	useOnWindow('scroll', $(() => {
		if (CSS.supports('animation-timeline', 'scroll()')) return;
		isScrolledFallback.value = window.scrollY > 100;
	}));

	// T7: Centralized click-outside for user menu (data-user-menu attr on container)
	useOnWindow('click', $((event: Event) => {
		const t = event.target as HTMLElement;
		if (!t.closest('[data-user-menu]')) {
			appState.showUserMenu = false;
		}
	}));

	// #360: chunk warm-up on intent for the modal / menu that mount only once opened.
	const warmLogin$ = $(() => warmLoginModal());
	const warmMenu$ = $(() => warmMenu());

	const logout = $(async () => {
		const result = await logoutAccount();
		if (!result.ok) console.error('Sign out failed:', result.error);
		window.location.reload();
	});

	// CSS animation-timeline: scroll() handles transparent→solid on compositor (zero latency).
	// JS fallback only fires on browsers without support.
	const headerClass = !isHomePage || isPortfolio(identity)
		? 'header-scrolled'
		: isScrolledFallback.value
			? 'header-scrolled'
			: 'header-home-transparent';

	return (
		<header
			class={`fixed top-0 left-0 right-0 z-50 transition-all duration-500 ease-in-out ${headerClass}`}
			style={{ height: '72px' }}
		>
			<div class="max-w-[1920px] mx-auto px-4 sm:px-6 lg:px-8 w-full h-full">
				<div class="relative flex items-center justify-between h-full">

					{/* LEFT: Logo mark + full store name (never baked into the image, so it's
					    never clipped and always matches theme.storeName) */}
					<div class="flex items-center flex-shrink-0">
						<Link href="/" aria-label={`${identity.storeName} — Go to homepage`} class="header-logo">
							<LogoImage class="header-logo-icon" width="28" height="28" />
							<span class="header-logo-text">{identity.storeName}</span>
						</Link>
					</div>

					{/* CENTER: Nav links — absolutely centered */}
					<nav class="hidden md:flex absolute left-1/2 top-1/2 -translate-x-1/2 -translate-y-1/2 items-center gap-10">
						{selling && (
							<Link
								href="/shop/"
								// Bundles only: data prefetch ran every route loader (layout identity/maintenance/auth + page data) per visible link (#362).
								prefetch="js"
								class={`header-nav-link ${location.url.pathname.startsWith('/shop') ? 'active' : ''}`}
							>
								Shop
							</Link>
						)}
						<Link
							href="/about/"
							class={`header-nav-link ${location.url.pathname.startsWith('/about') ? 'active' : ''}`}
						>
							About
						</Link>
						{identity.galleries && (
							<Link href="/galleries/" class={`header-nav-link ${location.url.pathname.startsWith('/galleries') ? 'active' : ''}`}>
								Galleries
							</Link>
						)}
						<Link
							href="/blog/"
							class={`header-nav-link ${location.url.pathname.startsWith('/blog') ? 'active' : ''}`}
						>
							Journal
						</Link>
						<Link
							href="/contact/"
							class={`header-nav-link ${location.url.pathname.startsWith('/contact') ? 'active' : ''}`}
						>
							Contact
						</Link>
					</nav>

					{/* RIGHT: Cart + Account icons */}
					<div class="flex items-center gap-1 flex-shrink-0">

						{/* Cart icon */}
						{selling && !(isOnCheckoutPage || isOnConfirmationPage) && (
							<button
								type="button"
								class="header-icon-btn cursor-pointer"
								onClick$={toggleCart}
								aria-label={`${totalQuantity.value} items in cart`}
								title="View cart"
							>
								<svg
									class="header-icon"
									width="22"
									height="22"
									viewBox="0 0 24 24"
									fill="none"
									stroke="currentColor"
									stroke-width="1.5"
								>
									<path d="M6 2L3 6v14a2 2 0 002 2h14a2 2 0 002-2V6l-3-4z"/>
									<line x1="3" y1="6" x2="21" y2="6"/>
									<path d="M16 10a4 4 0 01-8 0"/>
								</svg>
								{totalQuantity.value > 0 && (
									<span class="header-badge">{totalQuantity.value}</span>
								)}
							</button>
						)}

						{/* Account icon — desktop only */}
						{selling && (
							<div class="hidden md:flex header-icon-btn" ref={userMenuRef} data-user-menu>
								<svg
									data-warm="login"
									tabindex={-1}
									onPointerDown$={warmLogin$}
									onMouseEnter$={warmLogin$}
									onClick$={() => {
										if (appState.customer.id !== CUSTOMER_NOT_DEFINED_ID) {
											appState.showUserMenu = !appState.showUserMenu;
										} else {
											openLoginModal();
										}
									}}
									class="header-icon cursor-pointer"
									width="20"
									height="20"
									viewBox="0 0 24 24"
									fill="none"
									stroke="currentColor"
									stroke-width="1.5"
									aria-label={appState.customer.id !== CUSTOMER_NOT_DEFINED_ID ? 'Account menu' : 'Sign in'}
								>
									<path d="M20 21v-2a4 4 0 00-4-4H8a4 4 0 00-4 4v2"/>
									<circle cx="12" cy="7" r="4"/>
								</svg>

								{/* User dropdown */}
								{appState.showUserMenu && appState.customer.id !== CUSTOMER_NOT_DEFINED_ID && (
									<div
										class="header-user-dropdown absolute right-0 top-full mt-2 w-44 rounded-lg shadow-2xl z-10 overflow-hidden"
									>
										<div class="py-1">
											<button
												onClick$={() => { nav('/account'); appState.showUserMenu = false; }}
												class="block px-4 py-2.5 w-full text-left cursor-pointer"
											>
												Account
											</button>
											<button
												onClick$={logout}
												class="block w-full text-left px-4 py-2.5 cursor-pointer"
											>
												Logout
											</button>
										</div>
									</div>
								)}
							</div>
						)}

						{/* Mobile burger */}
						<button
							class="burger-btn header-icon-btn cursor-pointer"
							onPointerDown$={warmMenu$}
							onMouseEnter$={warmMenu$}
							onFocus$={warmMenu$}
							onClick$={() => (appState.showMenu = !appState.showMenu)}
							aria-label="Open menu"
						>
							<svg
								class="header-icon"
								width="24"
								height="24"
								viewBox="0 0 24 24"
								fill="none"
								stroke="currentColor"
								stroke-width="1.5"
								stroke-linecap="round"
							>
								<line x1="4" y1="7" x2="20" y2="7"/>
								<line x1="4" y1="12" x2="20" y2="12"/>
								<line x1="4" y1="17" x2="20" y2="17"/>
							</svg>
						</button>
					</div>
				</div>
			</div>

			{/* Mobile full-screen overlay */}
			{appState.showMenu && (
				<div class="mobile-overlay fixed inset-0 z-50 w-full h-full flex flex-col items-center justify-center px-6"
					style={{ minHeight: '100vh' }}
				>
					<button
						class="absolute top-5 right-5 p-2 rounded-lg transition-colors duration-200"
						style={{ color: '#9A9488' }}
						onClick$={() => (appState.showMenu = false)}
						aria-label="Close menu"
					>
						<svg xmlns="http://www.w3.org/2000/svg" width="24" height="24" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="1.5" stroke-linecap="round" stroke-linejoin="round" class="w-6 h-6"><path d="M18 6 6 18"/><path d="m6 6 12 12"/></svg>
					</button>

					<nav class="flex flex-col gap-4 w-full max-w-sm">
						{selling && (
							<Link
								href="/shop/"
								class={`mobile-nav-link ${location.url.pathname.startsWith('/shop') ? 'active' : ''}`}
								onClick$={() => { setTimeout(() => { appState.showMenu = false; }, 0); }}
							>
								Shop
							</Link>
						)}
						<Link
							href="/about/"
							class={`mobile-nav-link ${location.url.pathname.startsWith('/about') ? 'active' : ''}`}
							onClick$={() => { setTimeout(() => { appState.showMenu = false; }, 0); }}
						>
							About
						</Link>
						{identity.galleries && (
							<Link
								href="/galleries/"
								class={`mobile-nav-link ${location.url.pathname.startsWith('/galleries') ? 'active' : ''}`}
								onClick$={() => { setTimeout(() => { appState.showMenu = false; }, 0); }}
							>
								Galleries
							</Link>
						)}
						<Link
							href="/blog/"
							class={`mobile-nav-link ${location.url.pathname.startsWith('/blog') ? 'active' : ''}`}
							onClick$={() => { setTimeout(() => { appState.showMenu = false; }, 0); }}
						>
							Journal
						</Link>
						<Link
							href="/contact/"
							class={`mobile-nav-link ${location.url.pathname.startsWith('/contact') ? 'active' : ''}`}
							onClick$={() => { setTimeout(() => { appState.showMenu = false; }, 0); }}
						>
							Contact
						</Link>

						{selling && (
							<div class="w-16 h-px mx-auto my-2" style={{ background: '#2A2A28' }}></div>
						)}

						{selling && (
							<button
								class={`mobile-nav-link w-full ${
									location.url.pathname.startsWith('/account') || location.url.pathname.startsWith('/sign-in') || location.url.pathname.startsWith('/login')
										? 'active' : ''
								}`}
								data-warm="login"
								onPointerDown$={warmLogin$}
								onFocus$={warmLogin$}
								onClick$={() => {
									if (appState.customer.id !== CUSTOMER_NOT_DEFINED_ID) {
										appState.showMobileUserMenu = !appState.showMobileUserMenu;
									} else {
										// The menu closes with this: the modal gives focus back to its button.
										document.querySelector<HTMLElement>('.burger-btn')?.focus();
										openLoginModal();
										appState.showMenu = false;
									}
								}}
							>
								{appState.customer.id !== CUSTOMER_NOT_DEFINED_ID ? 'Account' : 'Sign In'}
							</button>
						)}

						{selling && appState.showMobileUserMenu && appState.customer.id !== CUSTOMER_NOT_DEFINED_ID && (
							<div class="w-full rounded-lg overflow-hidden" style={{ background: '#1A1A1A', border: '1px solid #2A2A28' }}>
								<button
									onClick$={() => {
										nav('/account');
										appState.showMobileUserMenu = false;
										appState.showMenu = false;
									}}
									class="mobile-sub-link w-full text-left cursor-pointer"
								>
									My Account
								</button>
								<button
									onClick$={logout}
									class="mobile-sub-link w-full text-left cursor-pointer"
								>
									Logout
								</button>
							</div>
						)}
					</nav>
				</div>
			)}
		</header>
	);
});
