/**
 * Focus for a native modal dialog that a component mounts and unmounts. `showModal` makes the page behind inert; this puts focus
 * on a known control, keeps Tab and Shift+Tab inside (the browser alone lets Tab leave for its own toolbar) and, on close,
 * gives focus back to the control that opened the dialog.
 */
const FOCUSABLE = 'a[href], button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])';

/** Opens `dialog` and focuses `initial`. Returns the release of the Tab listener. A native listener: preventDefault must be synchronous. */
export function openModalDialog(dialog: HTMLDialogElement, initial?: HTMLElement | null): () => void {
	if (!dialog.open) dialog.showModal();
	(initial ?? dialog).focus();
	const onKey = (e: KeyboardEvent) => {
		if (e.key !== 'Tab') return;
		const controls = [...dialog.querySelectorAll<HTMLElement>(FOCUSABLE)];
		if (!controls.length) return e.preventDefault();
		const first = controls[0]!, last = controls[controls.length - 1]!;
		const at = dialog.ownerDocument.activeElement;
		const outside = !controls.includes(at as HTMLElement);
		if (e.shiftKey && (outside || at === first)) { e.preventDefault(); last.focus(); }
		else if (!e.shiftKey && (outside || at === last)) { e.preventDefault(); first.focus(); }
	};
	dialog.addEventListener('keydown', onKey);
	return () => dialog.removeEventListener('keydown', onKey);
}

/** Closes `dialog` (the page is focusable again only after this) and returns focus to `opener`, if it is still on the page. */
export function closeModalDialog(dialog: HTMLDialogElement | null | undefined, opener: HTMLElement | null | undefined): void {
	if (dialog?.open) dialog.close();
	if (opener?.isConnected) opener.focus({ preventScroll: true });
}
