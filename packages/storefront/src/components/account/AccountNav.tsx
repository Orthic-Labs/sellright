import { $, component$, useSignal, useVisibleTask$ } from '@qwik.dev/core';
import { Link, useLocation } from '@qwik.dev/router';
import { ShoppingBagIcon, MapPinIcon, LockClosedIcon, HomeIcon, GiftIcon, HeartIcon, LogoutIcon, ShieldCheckIcon, type IconHandle } from '~/platform/gateway';
import { loadLoyaltyProgram } from '~/components/loyalty/loyalty-program';
import { logout } from '~/providers/shop/account/account';
import { LocalAddressService } from '~/services/LocalAddressService';
import { clearStoredAddress } from '~/utils/addressStorage';
import { useStoreIdentityLoader } from '~/routes/layout';
import { sells } from '~/utils/selling';

const navLinks: Array<{
	title: string;
	href: string;
	icon: IconHandle;
	showOnMobile: boolean;
	requiresRewards?: boolean;
	/** Not listed by a store that sells nothing (the page itself still works by URL). */
	requiresSelling?: boolean;
}> = [
	{
		title: 'Overview',
		href: '/account',
		icon: HomeIcon,
		showOnMobile: true,
	},
	{
		title: 'Orders',
		href: '/account/orders',
		icon: ShoppingBagIcon,
		showOnMobile: true,
		requiresSelling: true,
	},
	{
		title: 'Addresses',
		href: '/account/address-book',
		icon: MapPinIcon,
		showOnMobile: true,
		requiresSelling: true,
	},
	{
		title: 'Rewards',
		href: '/account/rewards',
		icon: GiftIcon,
		showOnMobile: true,
		requiresSelling: true,
		/** Only listed while the store's points program is on. */
		requiresRewards: true,
	},
	{
		title: 'Password',
		href: '/account/password',
		icon: LockClosedIcon,
		showOnMobile: true,
	},
	{
		title: 'Passkeys',
		href: '/account/passkeys',
		icon: ShieldCheckIcon,
		showOnMobile: true,
	},
	{
		title: 'Support',
		href: '/contact',
		icon: HeartIcon,
		showOnMobile: false,
	},
];

export const AccountNav = component$(() => {
	const location = useLocation();
	const selling = sells(useStoreIdentityLoader().value.identity);
	// The Rewards link only exists while the store runs a points program (the
	// page itself still works by URL for anyone holding points after it ends).
	const rewardsOn = useSignal(false);
	useVisibleTask$(async () => {
		if (!selling) return;
		rewardsOn.value = !!(await loadLoyaltyProgram());
	});

	const handleLogout = $(async () => {
		const result = await logout();
		if (!result.ok) {
			// Real failure surfaced (not swallowed): a 403 here means the server
			// session is still live, so local state is still cleared to match
			// user intent, but the failure is logged rather than pretended away.
			console.error('Sign out failed:', result.error);
		}
		LocalAddressService.clearAddresses();
		clearStoredAddress();
		window.location.reload();
	});

	return (
		<div class="sticky top-20 sm:top-16 z-40 border-b border-gray-200 bg-white" data-testid="account-nav">
			<div class="max-w-[1400px] mx-auto">
				<nav class="flex items-center justify-between sm:gap-6 lg:gap-8 overflow-x-auto scrollbar-hide px-1 sm:px-6 lg:px-8" style="-webkit-overflow-scrolling: touch;">
					{navLinks.filter((link) => (selling || !link.requiresSelling) && (!link.requiresRewards || rewardsOn.value)).map((link) => {
						const locationPathname = location.url.pathname;
						const normalizedLocation = locationPathname.replace(/\/$/, '');
						const normalizedHref = link.href.replace(/\/$/, '');
						const isActive = link.href === '/account'
							? normalizedLocation === normalizedHref
							: normalizedLocation.startsWith(normalizedHref);

						return (
							<Link
								key={link.href}
								href={link.href}
								class={`flex flex-1 sm:flex-none flex-col sm:flex-row items-center gap-0.5 sm:gap-2 whitespace-nowrap border-b-2 py-2 sm:py-4 px-0.5 sm:px-3 text-[10px] sm:text-sm font-medium transition-colors ${
									isActive
										? 'border-[var(--color-accent)] text-[var(--color-accent)]'
										: 'border-transparent text-gray-500 hover:border-gray-300 hover:text-gray-700'
								} ${!link.showOnMobile && selling ? 'hidden sm:flex' : ''}`}
							>
								<div class={`h-5 w-5 sm:h-4 sm:w-4 flex-shrink-0 [&_svg]:w-full [&_svg]:h-full ${isActive ? 'text-[var(--color-accent)]' : 'text-gray-400'}`} aria-hidden="true">
									<link.icon />
								</div>
								<span class="text-center">{link.title}</span>
							</Link>
						);
					})}
					<button
						onClick$={handleLogout}
						class="flex flex-1 sm:flex-none flex-col sm:flex-row items-center gap-0.5 sm:gap-2 whitespace-nowrap border-b-2 border-transparent py-2 sm:py-4 px-0.5 sm:px-3 text-[10px] sm:text-sm font-medium text-gray-500 hover:border-gray-300 hover:text-gray-700 transition-colors"
					>
						<span class="h-5 w-5 sm:h-4 sm:w-4 flex-shrink-0 text-gray-400 [&_svg]:w-full [&_svg]:h-full" aria-hidden="true">
							<LogoutIcon />
						</span>
						<span class="text-center">Sign out</span>
					</button>
				</nav>
			</div>
		</div>
	);
});

export default AccountNav;
