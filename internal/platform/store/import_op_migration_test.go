package store

import "testing"

func TestImportOpMigrationPreservesInFlightLegacyEvidence(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		db, closeDB := openBeforeVersion(t, config, state, "20261230490000")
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
		if got := upgraded.Catalog.ImportOp.Query().CountX(ctx); got != 0 {
			t.Fatalf("migration inferred %d filesystem checkpoints without inspecting the library", got)
		}
	})
}
