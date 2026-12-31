-- bonnyread: D25 tables=episode_infos,entities,tv_pack_downloads: preserve the original numbering of tombstones and outstanding pack provenance after catalogue folds
ALTER TABLE episode_infos ADD COLUMN provider_deleted boolean NOT NULL DEFAULT false;
UPDATE episode_infos SET provider_deleted = true WHERE id IN (SELECT id FROM items WHERE catalog_state = 'tombstoned');
DROP INDEX episodeinfo_season_id_episode_number;
CREATE UNIQUE INDEX episodeinfo_season_id_episode_number ON episode_infos (season_id, episode_number) WHERE NOT provider_deleted;
DROP INDEX entity_season_number;
CREATE UNIQUE INDEX entity_season_number ON entities (parent_id, number) WHERE kind = 'season' AND catalog_state <> 'tombstoned';
DROP INDEX tvpackdownload_title_slot_id_release_id;
CREATE INDEX tvpackdownload_title_slot_id_release_id ON tv_pack_downloads (title_slot_id, release_id);
ALTER TABLE metadata_refreshes ADD COLUMN merge_target character varying NULL;
