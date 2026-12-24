import { afterEach, describe, expect, it } from 'vitest';
import { closeModalDialog, openModalDialog } from './modal-dialog';

// jsdom has the element but not the modal methods.
const setup = () => {
	document.body.innerHTML = '<button id="opener">Enlarge</button><dialog><button id="close">Close</button><button id="prev">Previous</button><button id="next">Next</button></dialog>';
	const dialog = document.querySelector('dialog')!;
	dialog.showModal = () => dialog.setAttribute('open', '');
	dialog.close = () => dialog.removeAttribute('open');
	const get = (id: string) => document.getElementById(id)!;
	return { dialog, get };
};
const tab = (shiftKey = false) => {
	const e = new KeyboardEvent('keydown', { key: 'Tab', shiftKey, bubbles: true, cancelable: true });
	document.activeElement!.dispatchEvent(e);
	return e.defaultPrevented;
};
afterEach(() => { document.body.innerHTML = ''; });

describe('modal dialog focus', () => {
	it('opens with focus on the given control', () => {
		const { dialog, get } = setup();
		get('opener').focus();
		openModalDialog(dialog, get('close'));
		expect(dialog.open).toBe(true);
		expect(document.activeElement).toBe(get('close'));
	});
	it('wraps Tab and Shift+Tab inside the dialog and leaves the steps between to the browser', () => {
		const { dialog, get } = setup();
		openModalDialog(dialog, get('close'));
		expect(tab(true)).toBe(true);
		expect(document.activeElement).toBe(get('next'));
		expect(tab()).toBe(true);
		expect(document.activeElement).toBe(get('close'));
		expect(tab()).toBe(false);
	});
	it('closes and returns focus to the opener', () => {
		const { dialog, get } = setup();
		openModalDialog(dialog, get('close'));
		closeModalDialog(dialog, get('opener'));
		expect(dialog.open).toBe(false);
		expect(document.activeElement).toBe(get('opener'));
	});
	it('stops listening once released', () => {
		const { dialog, get } = setup();
		openModalDialog(dialog, get('next'))();
		expect(tab()).toBe(false);
	});
});
