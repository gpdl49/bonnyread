ALTER TABLE "indexers" ADD COLUMN "tv_categories" json NULL;
ALTER TABLE "indexers" ADD COLUMN "torrent_policy" json NULL;
ALTER TABLE "indexers" ADD COLUMN "download_client_hint" text NULL
  CONSTRAINT "indexers_torrent_clients_hinted_client" REFERENCES "torrent_clients" ("id") ON DELETE SET NULL;
