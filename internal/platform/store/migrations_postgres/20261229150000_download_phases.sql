-- Add the DLD-039 absence counter to "downloads".
-- Modify "downloads" table
ALTER TABLE "downloads" ADD COLUMN "absent_polls" bigint NOT NULL DEFAULT 0, ADD COLUMN "absent_since" timestamptz NULL;
