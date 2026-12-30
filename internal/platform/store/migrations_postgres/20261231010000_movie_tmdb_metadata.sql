ALTER TABLE metadata_docs ADD COLUMN pending_image_evictions jsonb NULL;
ALTER TABLE items ADD COLUMN tmdb_metadata jsonb NULL;
