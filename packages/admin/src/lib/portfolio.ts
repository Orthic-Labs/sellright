import type { StoreAccess } from '../api';

/** A site that sells nothing: its admin leaves out what only a shop needs, and its collections are galleries. */
export const isPortfolio = (store: Pick<StoreAccess, 'selling'> | null | undefined): boolean => store?.selling === false;

const SHOP_ONLY = ['/orders', '/subscriptions', '/returns', '/customers', '/fulfilment', '/products', '/inventory', '/bulk-stock', '/locations', '/discounts', '/gift-cards',
  '/account-credit', '/loyalty', '/reviews', '/affiliates', '/reports', '/waitlist', '/abandoned-carts', '/settings/payments', '/settings/sheerid', '/settings/shipping', '/tax-zones', '/currency-rates'];
/** What stays of these when a site sold before: its orders, and the people who placed them. */
const OF_OLD_ORDERS = ['/orders', '/returns', '/customers'];

const under = (list: string[], path: string) => list.some((p) => path === p || path.startsWith(`${p}/`));

/** Whether a portfolio's menu shows a page. Every page still opens by its address. */
export const inPortfolio = (path: string, hadOrders = false): boolean => !under(SHOP_ONLY, path) || (hadOrders && under(OF_OLD_ORDERS, path));

/** What this store calls a collection. */
export const galleryWords = (store: Pick<StoreAccess, 'selling'> | null | undefined) => (isPortfolio(store)
  ? { one: 'gallery', One: 'Gallery', Many: 'Galleries' } : { one: 'collection', One: 'Collection', Many: 'Collections' });
