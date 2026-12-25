-- The place of a collection among those with the same parent (#595). NULL, as every collection starts: after the placed ones, by name.
-- Additive: the previous release neither reads nor writes it.
ALTER TABLE "collection" ADD COLUMN "position" integer;
-- DOWN (never run automatically): ALTER TABLE "collection" DROP COLUMN "position";
