package store

import "testing"

func TestUsenetTargetUpgradePreservesExistingClientEvidence(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		db, closeDB := openBeforeVersion(t, config, state, "20261230470000")
		const torrent = "0190d3c0-0000-7000-8000-000000000001"
		const usenet = "0190d3c0-0000-7000-8000-000000000002"
		const reservation = "0190d3c0-0000-7000-8000-000000000003"
		const completed = "0190d3c0-0000-7000-8000-000000000004"
		_, err := db.ExecContext(ctx, `INSERT INTO downloads (id, release_title, release_id, nzb_url, add_intent, client_id, torrent_target)
			VALUES ('`+torrent+`', 'Torrent', 'release-torrent', 'magnet:fixture', true, 'hash', 'original-target'),
			       ('`+usenet+`', 'Usenet', 'release-usenet', 'https://indexer.invalid/nzb', true, 'known-ref', NULL),
			       ('`+reservation+`', 'Reservation', 'release-reserved', 'https://indexer.invalid/reserved', false, NULL, NULL),
			       ('`+completed+`', 'Imported', 'release-imported', 'https://indexer.invalid/imported', true, 'completed-ref', NULL)`)
		if err == nil {
			_, err = db.ExecContext(ctx, "UPDATE downloads SET phase = 'imported' WHERE id = $1", completed)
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
		torrentRow := upgraded.Catalog.Download.GetX(ctx, torrent)
		usenetRow := upgraded.Catalog.Download.GetX(ctx, usenet)
		if !torrentRow.AddIntent || torrentRow.ClientID != "hash" || torrentRow.TorrentTarget != "original-target" || torrentRow.UsenetTarget != "" {
			t.Fatalf("torrent evidence changed: %v", torrentRow)
		}
		if !usenetRow.AddIntent || usenetRow.ClientID != "known-ref" || usenetRow.TorrentTarget != "" || usenetRow.UsenetTarget != "" {
			t.Fatalf("legacy NZBFast ownership was changed: %v", usenetRow)
		}
		reservedRow := upgraded.Catalog.Download.GetX(ctx, reservation)
		completedRow := upgraded.Catalog.Download.GetX(ctx, completed)
		if reservedRow.AddIntent || reservedRow.UsenetTarget != "" ||
			!completedRow.AddIntent || completedRow.UsenetTarget != "" || completedRow.ClientID != "completed-ref" {
			t.Fatal("upgrade changed the ownership or add intent of a legacy Usenet row")
		}
		var isNull bool
		if err := upgraded.State.DB.QueryRowContext(ctx, "SELECT usenet_target IS NULL FROM downloads WHERE id = $1", usenet).Scan(&isNull); err != nil || !isNull {
			t.Fatalf("legacy NZBFast target must be NULL, got isNull=%v err=%v", isNull, err)
		}
	})
}
