-- bonnyread: D25 tables=tv_pack_downloads: an automatic season pack grab from the TV grab transaction has no season search or requester, so that provenance becomes optional (D30, EVL-093)
-- Modify "tv_pack_downloads" table
ALTER TABLE "tv_pack_downloads" ALTER COLUMN "search_job_id" DROP NOT NULL, ALTER COLUMN "search_created_at" DROP NOT NULL, ALTER COLUMN "requester_id" DROP NOT NULL;
