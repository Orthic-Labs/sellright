/** A store that does not sell (`selling: false`) is a site of pages and pictures: no cart, no checkout, no product. */
export const sells = (identity: { selling?: boolean }): boolean => identity.selling !== false;

/** The pages that a store has only while it sells. Orders and accounts from before stay within reach. */
export const isSellingPage = (pathname: string): boolean => /^\/(shop|products|collections|search)(\/|$)|^\/checkout\/?$/.test(pathname);
