package storetest

import (
	"database/sql"
	"testing"
	"time"
)

type LegacyTVAcquisition struct {
	SeasonID, TitleSlotID, FirstItemSlotID, SecondItemSlotID int64
	Path                                                     string
}

// SeedLegacyTVAcquisition writes a monitored two-episode TV placement using
// columns available before the catalog files and pack reservation migrations.
func SeedLegacyTVAcquisition(t *testing.T, db *sql.DB, postgres bool, rootID string) LegacyTVAcquisition {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := db.ExecContext(ctx, bindLegacySeed(postgres, query), args...); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
	}
	insert := func(query string, args ...any) int64 {
		t.Helper()
		var id int64
		if err := db.QueryRowContext(ctx, bindLegacySeed(postgres, query+" RETURNING id"), args...).Scan(&id); err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		return id
	}

	const slotID = "tv-acquisition-hd"
	exec(`INSERT INTO slot_definitions (id, created_at, updated_at, name, media_kind, quality_family, score_domain, discriminator)
		VALUES (?, ?, ?, 'TV Acquisition HD', 'tv', 'video', 'tv', 'HD')`, slotID, now, now)
	exec(`INSERT INTO root_folders (id, path, marker, media_kind, slot_definition_id, created_at)
		VALUES (?, '/fixtures/acquisition-tv', '8a7c83c8-154b-4cab-905d-236038772a31', 'tv', ?, ?)`, rootID, slotID, now)
	profileID := insert(`INSERT INTO quality_profiles (created_at, updated_at, name, media_kind, items, cutoff)
		VALUES (?, ?, 'TV Acquisition HD', 'tv', '[]', 'fixture')`, now, now)
	seriesID := insert(`INSERT INTO entities (created_at, updated_at, kind, title, sort_title, clean_title, year, catalog_state)
		VALUES (?, ?, 'series', 'The Paper Lighthouse', 'The Paper Lighthouse', 'thepaperlighthouse', 2024, 'complete')`, now, now)
	exec(`INSERT INTO series_infos (id, created_at, updated_at, original_language)
		VALUES (?, ?, ?, 'eng')`, seriesID, now, now)
	exec(`INSERT INTO external_ids (created_at, updated_at, provider, namespace, value, entity_id)
		VALUES (?, ?, 'tvdb', 'series', '900', ?)`, now, now, seriesID)
	seasonID := insert(`INSERT INTO entities (created_at, updated_at, kind, title, sort_title, clean_title, number, parent_id, catalog_state)
		VALUES (?, ?, 'season', 'Fog', 'Fog', 'fog', 1, ?, 'complete')`, now, now, seriesID)
	exec(`INSERT INTO external_ids (created_at, updated_at, provider, namespace, value, entity_id)
		VALUES (?, ?, 'tvdb', 'season', '911', ?)`, now, now, seasonID)
	titleID := insert(`INSERT INTO titles (created_at, updated_at, kind, media_kind, series_type, entity_id)
		VALUES (?, ?, 'series', 'tv', 'standard', ?)`, now, now, seriesID)
	const path = "tvdb-900"
	titleSlotID := insert(`INSERT INTO title_slots (created_at, updated_at, path, quality_profile_id, title_id, slot_definition_id, root_folder_id)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, now, now, path, profileID, titleID, slotID, rootID)

	episodeSlot := func(title, cleanTitle, tvdbID, airDate string, number int, releaseAt time.Time) int64 {
		t.Helper()
		itemID := insert(`INSERT INTO items (created_at, updated_at, kind, title, clean_title, release_at, release_precision, sort_key, container_id, catalog_state)
			VALUES (?, ?, 'episode', ?, ?, ?, 'instant', ?, ?, 'complete')`, now, now, title, cleanTitle, releaseAt, number, seasonID)
		exec(`INSERT INTO episode_infos (id, created_at, updated_at, season_number, episode_number, absolute_number, air_date, season_id)
			VALUES (?, ?, ?, 1, ?, ?, ?, ?)`, itemID, now, now, number, number, airDate, seasonID)
		exec(`INSERT INTO external_ids (created_at, updated_at, provider, namespace, value, item_id)
			VALUES (?, ?, 'tvdb', 'episode', ?, ?)`, now, now, tvdbID, itemID)
		return insert(`INSERT INTO item_slots (created_at, updated_at, monitored, item_id, title_slot_id, slot_definition_id)
			VALUES (?, ?, true, ?, ?, ?)`, now, now, itemID, titleSlotID, slotID)
	}
	return LegacyTVAcquisition{
		SeasonID: seasonID, TitleSlotID: titleSlotID, Path: path,
		FirstItemSlotID:  episodeSlot("First Lamp", "firstlamp", "930", "2024-07-15", 1, time.Date(2024, 7, 16, 3, 30, 0, 0, time.UTC)),
		SecondItemSlotID: episodeSlot("Second Light", "secondlight", "931", "2024-11-04", 2, time.Date(2024, 11, 5, 4, 30, 0, 0, time.UTC)),
	}
}
