-- Create "torrent_clients" table
CREATE TABLE "torrent_clients" ("id" character varying NOT NULL, "url" character varying NOT NULL, "mode" character varying NOT NULL, "username" character varying NOT NULL DEFAULT '', "secret" character varying NOT NULL DEFAULT '', PRIMARY KEY ("id"));
