package app

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/google/uuid"

	dlhousekeeping "github.com/gpdl49/bonnyread/internal/domain/downloads/housekeeping"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent/qbtest"
)

func TestDownloadOrphanCleanup(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		config := indexerTestConfig(t)
		config.Database = db
		app := openTestApp(t, config)
		ctx := t.Context()
		later := time.Now().Add(48 * time.Hour)
		write := func(parts ...string) string {
			path := filepath.Join(append([]string{app.downloadDir}, parts...)...)
			if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte("payload"), 0o600); err != nil {
				t.Fatal(err)
			}
			return path
		}
		held, orphan := uuid.NewString(), uuid.NewString()
		heldFile := write(qbittorrent.Category, held, "video.mkv")
		orphanFile := write(qbittorrent.Category, orphan, "video.mkv")
		// Outside the managed categories nothing is Bonnyread's to judge.
		foreign := write("other-category", "video.mkv")

		refused := func(why string) {
			t.Helper()
			if _, err := app.downloadWorkers().CleanOrphans(ctx, later); !errors.Is(err, dlhousekeeping.ErrIncomplete) {
				t.Fatalf("%s: err = %v", why, err)
			}
			assertFile(t, orphanFile, true)
		}
		refused("NZBFast cannot be listed")
		app.downloader = unconfiguredDownloader{}
		refused("no client is configured")

		fake := qbtest.New(app.downloadDir, qbittorrent.Cookie)
		t.Cleanup(fake.Close)
		configureFakeTorrent(t, app, fake)
		connection, err := app.torrentClient(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := connection.Adapter.Prepare(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := connection.Client.Add(ctx, qbittorrent.AddRequest{URL: "magnet:?xt=urn:btih:" + qbtest.Hash,
			Category: qbittorrent.Category, SavePath: filepath.Dir(heldFile)}); err != nil {
			t.Fatal(err)
		}
		fake.SetContentPath(heldFile)
		refused("the first listing has no predecessor")

		report, err := app.downloadWorkers().CleanOrphans(ctx, later)
		if err != nil {
			t.Fatal(err)
		}
		if report.Quarantined != 1 || report.QuarantinedBytes != int64(len("payload")) {
			t.Fatalf("report = %+v", report)
		}
		assertFile(t, orphanFile, false)
		assertFile(t, heldFile, true)
		assertFile(t, foreign, true)
	})
}
