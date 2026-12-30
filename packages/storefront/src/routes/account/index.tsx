import { $, component$, useContext, useOnDocument, useSignal, useTask$ } from '@qwik.dev/core';
import { isBrowser } from '@qwik.dev/core/build';
import { Button, HighlightedButton, ErrorMessage, PencilSquareIcon, ShieldCheckIcon, SustainabilityBadgeView, hasView, platformAction } from '~/platform/gateway';
import { Modal } from '~/components/modal/Modal';
import { LoyaltyBalanceCard } from '~/components/loyalty/LoyaltyBalanceCard';
import { APP_STATE } from '~/constants';
import {
	requestEmailChange,
	updateProfile,
} from '~/providers/shop/account/account';
import { getOrders } from '~/services/customer';
import { ActiveCustomer } from '~/types';
import { createSEOHead } from '~/utils/seo';
import { sells } from '~/utils/selling';
import { useStoreIdentityLoader } from '~/routes/layout';

// A17 mount point: a badge beside the loyalty balance. No base fallback: absent slot renders nothing.
const hasSustainabilityBadge = hasView('account.sustainability-badge');

export default component$(() => {
	const appState = useContext(APP_STATE);
	// A store that sells nothing has no orders or points to show, and asks for none.
	const selling = sells(useStoreIdentityLoader().value.identity);
	const isEditing = useSignal(false);
	const showModal = useSignal(false);
	const newEmail = useSignal('');
	const errorMessage = useSignal('');
	const saveError = useSignal('');
	const currentPassword = useSignal('');
	const orderCount = useSignal(0);
	const statsLoaded = useSignal(false);
	const update = {
		customer: {} as ActiveCustomer,
	};

	// T17: Load account data on qinit
	// The profile itself is read once, by the account layout (#362): this page only seeds the email field from it.
	useTask$(({ track }) => {
		const email = track(() => appState.customer.emailAddress);
		if (!isEditing.value) newEmail.value = email ?? '';
	});

	useOnDocument('qinit', $(async () => {
		if (!selling) return;
		// Real total from the API's own pagination — never the page length.
		const orders = await getOrders({ limit: 1 });
		orderCount.value = orders.total;
		statsLoaded.value = true;
	}));

	const updateCustomer = $(async (): Promise<void> => {
		// `title` is sent with the rest of the profile (PATCH /v1/shop/account/me accepts it); `UpdateProfileInput`
		// (providers/shop/account/account.ts) does not declare it yet, hence the assertion.
		saveError.value = '';
		try {
			await updateProfile({
				title: appState.customer.title,
				firstName: appState.customer.firstName,
				lastName: appState.customer.lastName,
				phone: appState.customer.phoneNumber,
			} as Parameters<typeof updateProfile>[0]);
		} catch {
			saveError.value = 'We could not save your details. Please try again.';
			return;
		}

		appState.customer.emailAddress !== newEmail.value
			? (showModal.value = true)
			: (isEditing.value = false);
	});

	const updateEmail = $(async (password: string, newEmail: string) => {
		const result = await requestEmailChange(newEmail, password);
		if (!result.ok) {
			errorMessage.value = result.message;
		} else {
			errorMessage.value = '';
			isEditing.value = false;
			showModal.value = false;
		}
	});

	return (
		<div>
			{/* Account Details Card */}
			{!isEditing.value && (
				<div class="bg-white rounded-lg shadow-soft border border-gray-100/50 p-6 mb-6">
					<div class="flex items-center justify-between gap-4">
						<div class="min-w-0">
							<h3 class="text-lg font-heading font-medium text-gray-900 mb-3">Account Details</h3>
							<div class="space-y-2 text-sm">
								<div class="flex items-center gap-2 text-gray-700">
									<span class="font-medium">Email:</span>
									<span class="min-w-0 break-words">{appState.customer?.emailAddress}</span>
								</div>
								{appState.customer?.phoneNumber && (
									<div class="flex items-center gap-2 text-gray-700">
										<span class="font-medium">Phone:</span>
										<span>{appState.customer?.phoneNumber}</span>
									</div>
								)}
							</div>
						</div>
						<button
							class="shrink-0 px-4 py-2 text-sm font-medium text-gray-700 bg-white border border-gray-300 rounded-lg hover:bg-[#F9F7F4] hover:border-[var(--color-accent)] hover:text-[var(--color-accent)] transition-all duration-200 flex items-center gap-2"
							onClick$={() => {
								isEditing.value = true;
								if (isBrowser) {
									window.scrollTo(0, 100);
								}
							}}
						>
							<PencilSquareIcon />
							<span>Edit</span>
						</button>
					</div>
				</div>
			)}

			{selling && (
				<>
					{/* Quick Stats Panel */}
					<LoyaltyBalanceCard />
					{hasSustainabilityBadge && <SustainabilityBadgeView orderCount={orderCount.value} statsLoaded={statsLoaded.value} />}

					<div class="mb-8">
						{/* Only what the API can actually report: the account order
						    endpoint's real `total`. No per-status breakdown (Delivered,
						    etc.) — the order-history list doesn't carry fulfillment state,
						    so that count would have to be fabricated. */}
						<a href="/account/orders/" class="block max-w-xs bg-white rounded-lg p-8 shadow-soft border border-gray-100/50 hover:shadow-medium transition-all duration-300 text-center group cursor-pointer no-underline">
							<div class="flex justify-center mb-4">
								<div class="w-12 h-12 bg-[#F5F0E8] rounded-full flex items-center justify-center transition-colors duration-300">
									<svg class="w-6 h-6 text-[var(--color-accent)] transition-colors duration-300" fill="none" stroke="currentColor" viewBox="0 0 24 24">
										<path stroke-linecap="round" stroke-linejoin="round" stroke-width="1.5" d="M16 11V7a4 4 0 00-8 0v4M5 9h14l1 12H4L5 9z"></path>
									</svg>
								</div>
							</div>
							<div class="text-4xl font-heading font-light text-[var(--color-accent)] mb-2">
								{statsLoaded.value ? (
									orderCount.value
								) : (
									<div class="h-10 w-16 mx-auto bg-gray-200 rounded animate-pulse" />
								)}
							</div>
							<div class="text-xs uppercase tracking-wider text-gray-600 font-medium mb-3">
								Total Orders
							</div>
							<div class="text-xs text-gray-500 group-hover:text-[var(--color-accent)] transition-colors">
								View all orders →
							</div>
						</a>
					</div>
				</>
			)}

			{/* Email Change Modal */}
			<Modal
				open={showModal.value}
				title="Confirm E-Mail address change"
				onSubmit$={() => {
					updateEmail(currentPassword.value, newEmail.value);
				}}
				onCancel$={() => {
					showModal.value = false;
				}}
			>
				<div q:slot="modalIcon">
					<ShieldCheckIcon forcedClass="h-10 w-10 text-primary-500" />
				</div>
				<div q:slot="modalContent" class="space-y-4">
					<p>We will send a verification E-Mail to {newEmail.value}</p>

					<div class="space-y-1">
						<label html-for="password">Confirm the change by entering your password:</label>
						<input
							type="password"
							name="password"
							onChange$={(_, el) => {
								currentPassword.value = el.value;
							}}
							class="w-full"
						/>
					</div>

					{errorMessage.value !== '' && (
						<ErrorMessage
							heading="We ran into a problem changing your E-Mail!"
							message={errorMessage.value}
						/>
					)}
				</div>
			</Modal>

			{/* Edit Profile Form */}
			{isEditing.value && (
				<div class="bg-white rounded-lg shadow-soft border border-gray-100/50 p-6 mb-6">
					<h3 class="text-lg font-heading font-medium text-gray-900 mb-6">Edit Profile</h3>

					<div class="gap-4 grid grid-cols-1 md:grid-cols-2">
						<div class="md:col-span-2 md:w-1/4">
							<label class="block text-sm font-medium text-gray-700 mb-1">Title</label>
							<input
								type="text"
								value={appState.customer?.title}
								onInput$={(_, el) => {
									update.customer.title = el.value;
								}}
								class="block w-full border-gray-300 rounded-md shadow-sm focus:ring-[var(--color-accent)] focus:border-[var(--color-accent)] text-sm"
							/>
						</div>

						<div>
							<label html-for="firstName" class="block text-sm font-medium text-gray-700 mb-1">
								First Name
							</label>
							<input
								type="text"
								value={appState.customer?.firstName}
								onChange$={(_, el) => {
									if (el.value !== '') {
										update.customer.firstName = el.value;
									}
								}}
								class="block w-full border-gray-300 rounded-md shadow-sm focus:ring-[var(--color-accent)] focus:border-[var(--color-accent)] text-sm"
							/>
						</div>

						<div>
							<label html-for="lastName" class="block text-sm font-medium text-gray-700 mb-1">
								Last Name
							</label>
							<input
								type="text"
								value={appState.customer?.lastName}
								onChange$={(_, el) => {
									if (el.value !== '') {
										update.customer.lastName = el.value;
									}
								}}
								class="block w-full border-gray-300 rounded-md shadow-sm focus:ring-[var(--color-accent)] focus:border-[var(--color-accent)] text-sm"
							/>
						</div>

						<div>
							<label class="block text-sm font-medium text-gray-700 mb-1">E-Mail</label>
							<input
								type="email"
								value={appState.customer?.emailAddress}
								onChange$={(_, el) => {
									if (el.value !== '') {
										newEmail.value = el.value;
									}
								}}
								class="block w-full border-gray-300 rounded-md shadow-sm focus:ring-[var(--color-accent)] focus:border-[var(--color-accent)] text-sm"
							/>
						</div>

						<div>
							<label class="block text-sm font-medium text-gray-700 mb-1">Phone Number</label>
							<input
								type="tel"
								value={appState.customer?.phoneNumber}
								onChange$={(_, el) => {
									update.customer.phoneNumber = el.value;
								}}
								class="block w-full border-gray-300 rounded-md shadow-sm focus:ring-[var(--color-accent)] focus:border-[var(--color-accent)] text-sm"
							/>
						</div>
					</div>

					{saveError.value !== '' && <p class="mt-4 text-sm text-red-700" role="alert">{saveError.value}</p>}
					<div class="flex gap-3 mt-6">
						<HighlightedButton
							onClick$={platformAction('ui.press', $(() => {
								appState.customer = { ...appState.customer, ...update.customer };
								updateCustomer();
							}))}
							icon="check"
							text=" &nbsp; Save Changes"
						/>

						<Button
							onClick$={platformAction('ui.press', $(() => {
								isEditing.value = false;
							}))}
							icon="x-mark"
							iconClass="w-4 h-4"
							text=" &nbsp; Cancel"
						/>
					</div>
				</div>
			)}
		</div>
	);
});

export const head = () => {
	return createSEOHead({
		title: 'My Account',
		description: 'Manage your account settings, view orders, update personal information and shipping addresses.',
		noindex: true,
	});
};
