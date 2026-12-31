import type { CartContextState } from './CartContext';

/** The server has the bag as shown: it exists there, holds lines, and no add or change is on its way. */
export const isCartSaved = (cartState: Pick<CartContextState, 'cart' | 'isLoading' | 'pendingAdds'>): boolean =>
	!!cartState.cart.token && cartState.cart.lines.length > 0 && !cartState.isLoading && !(cartState.pendingAdds ?? 0);
