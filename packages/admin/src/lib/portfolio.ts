import type { StoreAccess } from '../api';

type Site = Pick<StoreAccess, 'selling' | 'portfolio'> | null | undefined;

/** A site that sells nothing: its admin leaves out what only a shop needs. */
export const sellsNothing = (store: Site): boolean => store?.selling === false;
/** A site of galleries: that is what its collections are called. It may sell prints as well. */
export const isPortfolio = (store: Site): boolean => store?.portfolio === true || sellsNothing(store);

const SHOP_ONLY = ['/orders', '/subscriptions', '/returns', '/customers', '/fulfilment', '/products', '/inventory', '/bulk-stock', '/locations', '/discounts', '/gift-cards',
  '/account-credit', '/loyalty', '/reviews', '/affiliates', '/reports', '/waitlist', '/abandoned-carts', '/settings/payments', '/settings/sheerid', '/settings/shipping', '/tax-zones', '/currency-rates'];
/** What stays of these when a site sold before: its orders, and the people who placed them. */
const OF_OLD_ORDERS = ['/orders', '/returns', '/customers'];

const under = (list: string[], path: string) => list.some((p) => path === p || path.startsWith(`${p}/`));

/** Whether the menu of a site that sells nothing shows a page. Every page still opens by its address. */
export const inPortfolio = (path: string, hadOrders = false): boolean => !under(SHOP_ONLY, path) || (hadOrders && under(OF_OLD_ORDERS, path));

/** What this store calls a collection. */
export const galleryWords = (store: Site) => (isPortfolio(store)
  ? { one: 'gallery', One: 'Gallery', Many: 'Galleries' } : { one: 'collection', One: 'Collection', Many: 'Collections' });
