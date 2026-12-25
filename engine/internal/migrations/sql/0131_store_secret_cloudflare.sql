-- The key of a store's own Cloudflare zone, which clears its cache (#334). Widens the list of providers: every row that was allowed still
-- is, and the previous release writes none of the new kind.
ALTER TABLE "store_secret" DROP CONSTRAINT "store_secret_provider_check";--> statement-breakpoint
ALTER TABLE "store_secret" ADD CONSTRAINT "store_secret_provider_check" CHECK ("provider" IN ('stripe', 'nmi', 'sezzle', 'smtp', 's3', 'cloudflare'));
-- DOWN (never run automatically): DELETE FROM store_secret WHERE provider = 'cloudflare'; then the constraint of 0127 (the key is lost)
