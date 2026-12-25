-- An object in a bucket belongs to one picture at most (#589): deleting a picture removes its object later, and a second picture would lose
-- its original with it. Additive: the previous release writes a new object for every row.
CREATE UNIQUE INDEX "asset_original_object_idx" ON "asset_original" ("place", "object_key");
-- DOWN (never run automatically): DROP INDEX "asset_original_object_idx";
