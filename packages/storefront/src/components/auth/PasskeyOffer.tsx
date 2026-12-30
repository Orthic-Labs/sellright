import { $, component$, noSerialize, useSignal, useVisibleTask$, type NoSerialize, type QRL } from '@qwik.dev/core';
import { confirmMailboxGrant, enrolPasskey, passkeyOptions, requestGrantWithPassword, type PasskeyFailure } from '~/providers/shop/account/passkeys';
import { dismissPasskeyOffer } from '~/providers/shop/account/passkey-offer';

const PRIMARY =
	'w-full flex justify-center py-3 px-4 border border-transparent rounded-md shadow-sm text-sm font-medium text-white bg-[var(--color-accent)] hover:bg-[var(--color-accent-hover)] cursor-pointer disabled:opacity-60';
const SECONDARY =
	'w-full flex justify-center py-3 px-4 border border-[var(--color-card-border)] rounded-md shadow-sm text-sm font-medium text-[var(--color-ink)] bg-white cursor-pointer disabled:opacity-60';

/** How long an error stays on screen before the sign-in goes on. */
export const OFFER_ERROR_MS = 2500;

const deviceLabel = (): string => /iPhone|iPad|Android|Mac|Windows/.exec(navigator.userAgent)?.[0] ?? 'This device';

/** Everything before the device prompt. */
async function prepare(password?: string, proof?: string) {
	const grant = proof ? await confirmMailboxGrant(proof) : await requestGrantWithPassword(password ?? '');
	return grant.ok ? passkeyOptions(grant.grant) : grant;
}

/**
 * The one step after a sign-in that used no passkey. Nothing here holds the customer back: every way out calls `onDone$`.
 * The engine adds a passkey only against a proof: the password just typed, or the one-time `proof` that came with a sign-in
 * by Google, Apple or mail.
 */
export const PasskeyOffer = component$<{ password?: string; proof?: string; onDone$: QRL<() => unknown> }>(({ password, proof, onDone$ }) => {
	const busy = useSignal(false);
	const error = useSignal('');
	// Made ready while the step is read, so that the click opens the device prompt at once.
	const ready = useSignal<NoSerialize<ReturnType<typeof prepare>>>();
	useVisibleTask$(() => { ready.value ??= noSerialize(prepare(password, proof)); }, { strategy: 'document-ready' });

	const failed = $(async (res: PasskeyFailure) => {
		if (!res.cancelled) {
			error.value = res.message;
			await new Promise((resolve) => setTimeout(resolve, OFFER_ERROR_MS));
		}
		await onDone$();
	});

	const add = $(async () => {
		if (busy.value) return;
		busy.value = true;
		const got = await (ready.value ??= noSerialize(prepare(password, proof)))!;
		const res = got.ok ? await enrolPasskey(got.options, deviceLabel()) : got;
		if (!res.ok) return failed(res);
		await onDone$();
	});

	return (
		<div class="space-y-3 text-center" data-testid="passkey-offer">
			<h1 class="font-heading text-2xl font-bold text-[var(--color-ink)]">Sign in faster next time</h1>
			<p class="pb-3 text-sm text-[var(--color-ink-soft)]">Add a passkey so you can sign in with your fingerprint, face or device PIN.</p>
			{error.value && (
				<p class="text-sm text-red-700" role="alert">
					{error.value}
				</p>
			)}
			<button type="button" class={PRIMARY} data-testid="passkey-offer-add" disabled={busy.value} onClick$={add}>
				Add a passkey
			</button>
			<button
				type="button"
				class={SECONDARY}
				data-testid="passkey-offer-skip"
				disabled={busy.value}
				onClick$={async () => {
					dismissPasskeyOffer();
					await onDone$();
				}}
			>
				Not now
			</button>
		</div>
	);
});
