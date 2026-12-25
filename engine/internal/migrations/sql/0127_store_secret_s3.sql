-- The secret key of a store's bucket for private originals (#589). Widens the list of providers: every row that was allowed still is,
-- and the previous release writes none of the new kind.
ALTER TABLE "store_secret" DROP CONSTRAINT "store_secret_provider_check";--> statement-breakpoint
ALTER TABLE "store_secret" ADD CONSTRAINT "store_secret_provider_check" CHECK ("provider" IN ('stripe', 'nmi', 'sezzle', 'smtp', 's3'));
-- DOWN (never run automatically): DELETE FROM store_secret WHERE provider = 's3'; then the constraint of 0071 (the bucket's key is lost)
