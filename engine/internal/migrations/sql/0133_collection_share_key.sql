-- The key in the private link of a gallery (#584): who has the link sees the gallery, also when it is not on the site. NULL: no link.
-- Additive: the previous release neither reads nor writes it.
ALTER TABLE "collection" ADD COLUMN "share_key" text;--> statement-breakpoint
CREATE UNIQUE INDEX "collection_share_key" ON "collection" ("store_id", "share_key") WHERE "share_key" IS NOT NULL;
-- DOWN (never run automatically): ALTER TABLE "collection" DROP COLUMN "share_key"; (every private link stops working)
