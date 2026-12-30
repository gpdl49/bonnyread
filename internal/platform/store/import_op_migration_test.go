package store

import (
	"testing"
	"time"
)

func TestImportOpMigrationPreservesInFlightLegacyEvidence(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		db, closeDB := openBeforeVersion(t, config, state, "20261231200300")
		const movie = "0190d3c0-0000-7000-8000-000000000011"
		const episode = "0190d3c0-0000-7000-8000-000000000012"
		const pack = "0190d3c0-0000-7000-8000-000000000013"
		const placement = "0190d3c0-0000-7000-8000-000000000014"
		const marker = "0190d3c0-0000-7000-8000-000000000015"
		_, err := db.ExecContext(ctx, `INSERT INTO downloads
			(id, release_title, release_id, nzb_url, phase, source_path, library_path, sha256, size_bytes) VALUES
			($1, 'Movie', 'movie-release', 'https://indexer.invalid/movie', 'importing', 'movie/source.mkv', 'movie/movie.mkv', 'movie-digest', 100),
			($2, 'Episode', 'episode-release', 'https://indexer.invalid/episode', 'importing', 'tv/source.mkv', 'show/episode.mkv', 'episode-digest', 200),
			($3, 'Season', 'season-release', 'https://indexer.invalid/season', 'importing', NULL, NULL, NULL, NULL)`, movie, episode, pack)
		if err == nil {
			_, err = db.ExecContext(ctx, `INSERT INTO tv_pack_placements
				(id, ordinal, root_marker, source_path, library_path, sha256, size_bytes, item_slot_ids, download_id) VALUES
				($1, 0, $2, 'tv/season/episode.mkv', 'show/season/episode.mkv', 'pack-digest', 300, '[42]', $3)`,
				placement, marker, pack)
		}
		now := time.Now().UTC()
		if err == nil {
			for _, seed := range []struct {
				query string
				args  []any
			}{
				{`INSERT INTO slot_definitions (id,created_at,updated_at,media_kind,name,quality_family,score_domain,discriminator) VALUES ('g3-fixture',?,?,'movie','G3','video','movie','G3')`, []any{now, now}},
				{`INSERT INTO root_folders (id,path,media_kind,marker,created_at) VALUES ('g3-root','/fixtures/movies','movie',?,?)`, []any{marker, now}},
				{`INSERT INTO quality_profiles (id,name,media_kind,items,cutoff,created_at,updated_at) VALUES (50,'G3','movie','[]','WEBDL-1080p',?,?)`, []any{now, now}},
				{`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,release_precision,sort_key,catalog_state) VALUES (500,?,?,'movie','One','one','unknown',0,'stub')`, []any{now, now}},
				{`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,item_id) VALUES (400,?,?,'movie','movie',500)`, []any{now, now}},
				{`INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,title_id,slot_definition_id,root_folder_id) VALUES (410,?,?,'One',50,400,'g3-fixture','g3-root')`, []any{now, now}},
				{`INSERT INTO item_slots (id,created_at,updated_at,monitored,item_id,title_slot_id,slot_definition_id) VALUES (420,?,?,true,500,410,'g3-fixture')`, []any{now, now}},
				{`INSERT INTO download_targets (created_at,download_id,item_id,slot_definition_id,item_slot_id,root_folder_id,library_path,retire) VALUES
					(?,?,500,'g3-fixture',420,'g3-root','other/extra.mkv','[{"fileId":10,"rootId":"g3-root","relPath":"other/old.mkv","sizeBytes":100}]')`, []any{now, movie}},
				{`INSERT INTO recycle_entries (root_folder_id,rel_path,bin,bin_path,size_bytes,content_key,retired_at) VALUES
					('g3-root','other/old.mkv','/fixtures/bin','/fixtures/bin/g3-root/other/old.mkv',100,'legacy-key',?)`, []any{now}},
			} {
				if _, err = db.ExecContext(ctx, Bind(config.IsPostgres(), seed.query), seed.args...); err != nil {
					break
				}
			}
		}
		closeErr := closeDB()
		if err != nil {
			t.Fatal(err)
		}
		if closeErr != nil {
			t.Fatal(closeErr)
		}

		upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		movieRow := upgraded.Catalog.Download.GetX(ctx, movie)
		episodeRow := upgraded.Catalog.Download.GetX(ctx, episode)
		packRow := upgraded.Catalog.TVPackPlacement.Query().OnlyX(ctx)
		if movieRow.LibraryPath != "movie/movie.mkv" || movieRow.Sha256 != "movie-digest" || movieRow.SizeBytes != 100 {
			t.Fatal("movie journal changed during upgrade")
		}
		if episodeRow.LibraryPath != "show/episode.mkv" || episodeRow.Sha256 != "episode-digest" || episodeRow.SizeBytes != 200 {
			t.Fatal("episode journal changed during upgrade")
		}
		if packRow.DownloadID != pack || packRow.FileID != nil || packRow.Cleaned || packRow.Sha256 != "pack-digest" {
			t.Fatal("pending legacy pack placement was changed during upgrade")
		}
		target := upgraded.Catalog.DownloadTarget.Query().OnlyX(ctx)
		if target.LibraryPath == nil || *target.LibraryPath != "other/extra.mkv" ||
			len(target.Retire) != 1 || target.Retire[0].RelPath != "other/old.mkv" {
			t.Fatal("legacy extra or retirement evidence was changed during upgrade")
		}
		recycled := upgraded.Catalog.RecycleEntry.Query().OnlyX(ctx)
		if recycled.BinPath != "/fixtures/bin/g3-root/other/old.mkv" || recycled.ContentKey != "legacy-key" {
			t.Fatal("legacy recycle entry was changed during upgrade")
		}
		if got := upgraded.Catalog.ImportOp.Query().CountX(ctx); got != 0 {
			t.Fatalf("migration inferred %d filesystem checkpoints without inspecting the library", got)
		}
	})
}
