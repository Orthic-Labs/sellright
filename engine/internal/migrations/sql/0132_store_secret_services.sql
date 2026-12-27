-- The keys of Listmonk, SheerID and a store's own Turnstile, which were in store.config (#685). Widens the list of providers: every row
-- that was allowed still is, and the previous release writes none of the new kinds.
ALTER TABLE "store_secret" DROP CONSTRAINT "store_secret_provider_check";--> statement-breakpoint
ALTER TABLE "store_secret" ADD CONSTRAINT "store_secret_provider_check" CHECK ("provider" IN ('stripe', 'nmi', 'sezzle', 'smtp', 's3', 'cloudflare', 'listmonk', 'sheerid', 'turnstile'));
-- DOWN (never run automatically): DELETE FROM store_secret WHERE provider IN ('listmonk', 'sheerid', 'turnstile'); then the constraint of 0131 (the keys are lost)
