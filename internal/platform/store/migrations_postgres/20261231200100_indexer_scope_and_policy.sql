ALTER TABLE "indexers"
  ADD COLUMN "tv_categories" jsonb NULL,
  ADD COLUMN "torrent_policy" jsonb NULL,
  ADD COLUMN "download_client_hint" character varying NULL
    CONSTRAINT "indexers_torrent_clients_hinted_client" REFERENCES "torrent_clients" ("id") ON DELETE SET NULL;
