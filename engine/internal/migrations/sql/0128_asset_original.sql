-- The untouched file behind a picture, kept in the store's private bucket (#589). A row without a picture is an upload that is not finished,
-- or belongs to a picture that was deleted; past delete_after its object is removed, then the row. A row with neither stays. place is the
-- bucket the object is in: after a change of bucket, rows of the old one are left alone. Additive: the previous release never reads it.
CREATE TABLE "asset_original" (
  "id" uuid PRIMARY KEY,
  "store_id" uuid NOT NULL REFERENCES "store"("id"),
  "asset_id" uuid UNIQUE REFERENCES "asset"("id") ON DELETE SET NULL,
  "place" text NOT NULL,
  "object_key" text NOT NULL,
  "name" text NOT NULL,
  "bytes" bigint NOT NULL,
  "sha256" text,
  "delete_after" timestamptz,
  "created_at" timestamptz NOT NULL DEFAULT now()
);--> statement-breakpoint
CREATE INDEX "asset_original_due_idx" ON "asset_original" ("store_id", "delete_after") WHERE "delete_after" IS NOT NULL;--> statement-breakpoint
ALTER TABLE "asset_original" ENABLE ROW LEVEL SECURITY;--> statement-breakpoint
ALTER TABLE "asset_original" FORCE ROW LEVEL SECURITY;--> statement-breakpoint
CREATE POLICY "tenant_isolation" ON "asset_original" USING ("store_id" = nullif(current_setting('app.current_store', true), '')::uuid) WITH CHECK ("store_id" = nullif(current_setting('app.current_store', true), '')::uuid);
-- DOWN (never run automatically): DROP TABLE "asset_original"; (the store forgets which originals belong to its pictures; the objects stay in the bucket)
