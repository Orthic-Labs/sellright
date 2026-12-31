import { describe, expect, it } from 'vitest';
import { isCartSaved } from './cart-saved';

type State = Parameters<typeof isCartSaved>[0];
const state = (over: Partial<State> = {}, cart: object = {}): State => ({ cart: { token: 't', lines: [{ sku: 'A' }], ...cart }, isLoading: false, pendingAdds: 0, ...over }) as State;

describe('isCartSaved (#811): the bag asks for its wallet buttons', () => {
	it('once the server has it', () => {
		expect(isCartSaved(state())).toBe(true);
		expect(isCartSaved(state({ pendingAdds: undefined }))).toBe(true);
	});
	it('not while an add or a change is on its way, nor for a bag the server does not have or that is empty', () => {
		expect(isCartSaved(state({ pendingAdds: 1 }))).toBe(false); // also an add to a bag that exists already
		expect(isCartSaved(state({ isLoading: true }))).toBe(false);
		expect(isCartSaved(state({}, { token: null }))).toBe(false);
		expect(isCartSaved(state({}, { lines: [] }))).toBe(false);
	});
});
