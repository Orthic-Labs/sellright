-- Pictures of a collection that are not products: a gallery (#578). The order is position, then asset_id. Deleting a collection
-- drops its list and keeps the pictures; a picture in a gallery cannot be deleted. Additive: the previous release never reads it.
CREATE TABLE "collection_asset" (
  "store_id" uuid NOT NULL REFERENCES "store"("id"),
  "collection_id" uuid NOT NULL REFERENCES "collection"("id") ON DELETE CASCADE,
  "asset_id" uuid NOT NULL REFERENCES "asset"("id"),
  "position" integer NOT NULL DEFAULT 0,
  PRIMARY KEY ("collection_id", "asset_id")
);--> statement-breakpoint
CREATE INDEX "collection_asset_order_idx" ON "collection_asset" ("collection_id", "position", "asset_id");--> statement-breakpoint
CREATE INDEX "collection_asset_asset_idx" ON "collection_asset" ("asset_id");--> statement-breakpoint
ALTER TABLE "collection_asset" ENABLE ROW LEVEL SECURITY;--> statement-breakpoint
ALTER TABLE "collection_asset" FORCE ROW LEVEL SECURITY;--> statement-breakpoint
CREATE POLICY "tenant_isolation" ON "collection_asset" USING ("store_id" = nullif(current_setting('app.current_store', true), '')::uuid) WITH CHECK ("store_id" = nullif(current_setting('app.current_store', true), '')::uuid);
-- DOWN (never run automatically): DROP TABLE "collection_asset"; (the galleries' picture lists are lost)
