// The sign-in page's methods (SignInPanel) in a dialog over the page the visitor is on.
import { $, component$, useContext, useSignal, useStyles$, useVisibleTask$, type QRL } from '@qwik.dev/core';
import { useLocation } from '@qwik.dev/router';
import { APP_STATE } from '~/constants';
import { closeModalDialog, openModalDialog } from '~/utils/modal-dialog';
import { isCheckoutPage } from '~/utils/route-helpers';
import { safeAfterSignInUrl, type SignInMethods } from '~/utils/sign-in-next';
import { adoptSession } from './adopt-session';
import { SignInPanel } from './SignInPanel';

export interface LoginModalProps {
	isOpen: boolean;
	methods: SignInMethods;
	onClose$: QRL<() => void>;
	onLoginSuccess$?: QRL<() => void>;
	/** The opener asks for this same address, whatever the store's after-sign-in one is. */
	stay?: boolean;
}

// The card hangs from the top, so a view of another height moves nothing above it.
const STYLES = `.sr-login{position:fixed;inset:0;width:100%;height:100%;max-width:100%;max-height:100%;margin:0;padding:1rem;border:0;box-sizing:border-box;overflow-y:auto;background:rgba(0,0,0,.8)}
.sr-login[open]{display:flex;justify-content:center;align-items:flex-start}
.sr-login::backdrop{background:transparent}
body:has(.sr-login[open]){overflow:hidden}`;

const LoginDialog = component$<Omit<LoginModalProps, 'isOpen'>>((props) => {
	useStyles$(STYLES);
	const appState = useContext(APP_STATE);
	const location = useLocation();
	const dialog = useSignal<HTMLDialogElement>();
	/** The methods are rendered into the open dialog: focus and measured widths need it shown. */
	const ready = useSignal(false);
	const signedIn = useSignal(false);
	// The checkout stays on its page and is never offered a passkey.
	const stays = !!props.onLoginSuccess$ || isCheckoutPage(location.url.toString());

	useVisibleTask$(({ cleanup }) => {
		const el = dialog.value!;
		const opener = el.ownerDocument.activeElement as HTMLElement | null;
		const release = openModalDialog(el);
		ready.value = true;
		cleanup(() => {
			release();
			closeModalDialog(el, opener);
		});
	}, { strategy: 'document-ready' });

	const onSession$ = $(async () => {
		signedIn.value = true;
		await adoptSession(appState);
	});

	const finish = $(async () => {
		if (stays) {
			const then = props.onLoginSuccess$;
			await props.onClose$();
			await then?.();
			return;
		}
		// The store's address, else this very page again, so that the server renders it signed in.
		const url = props.stay ? null : safeAfterSignInUrl(props.methods.afterSignInUrl);
		if (url) window.location.assign(url);
		else window.location.reload();
	});

	// Closing after the sign-in (at the passkey offer) still finishes it.
	const close = $(() => (signedIn.value ? finish() : props.onClose$()));

	return (
		<dialog
			ref={dialog}
			class="sr-login"
			role="dialog"
			aria-modal="true"
			aria-label="Sign in"
			preventdefault:cancel
			onCancel$={close}
		>
			<div data-testid="login-modal-backdrop" class="fixed inset-0" onClick$={close} />
			<div class="relative w-full max-w-md mt-[4vh] mb-4 rounded-2xl bg-[var(--color-parchment)] px-5 py-8 sm:px-8">
				<button type="button" aria-label="Close" data-testid="login-modal-close" onClick$={close} class="absolute right-2 top-2 h-11 w-11 text-2xl leading-none text-[var(--color-ink-soft)] cursor-pointer">
					×
				</button>
				{ready.value && <SignInPanel methods={props.methods} modal offer={!stays} onSession$={onSession$} onDone$={finish} />}
			</div>
		</dialog>
	);
});

export default component$<LoginModalProps>((props) => {
	if (!props.isOpen) return null;
	return <LoginDialog methods={props.methods} onClose$={props.onClose$} onLoginSuccess$={props.onLoginSuccess$} stay={props.stay} />;
});
