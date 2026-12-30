// Stands in for @stripe/stripe-js/pure in a build without outside script (vite.config.ts): Stripe.js is never asked for.
export const loadStripe = async (): Promise<null> => null;
