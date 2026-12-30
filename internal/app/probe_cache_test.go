package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"

	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/proberesult"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// TestProbeCache checks the database probe cache (IMP-010–012): a file is
// probed once per ContentKey and prober schema version, changed content is
// probed again, a stale version is re-probed when read, and a node without
// ffprobe still reads cached results.
func TestProbeCache(t *testing.T) {
	t.Run("sqlite", func(t *testing.T) { testProbeCache(t, newScanFixture(t)) })
	t.Run("postgres", func(t *testing.T) {
		config := rootFolderTestConfig(t, false)
		config.Database = store.PostgreSQL(storetest.PostgresDSN(t))
		core := openTestApp(t, config)
		root, err := libraryroots.DefaultMovieRoot(t.Context(), core.store.Catalog)
		if err != nil {
			t.Fatal(err)
		}
		testProbeCache(t, &scanFixture{t: t, ctx: t.Context(), core: core, root: root})
	})
}

func testProbeCache(t *testing.T, f *scanFixture) {
	rel := "Probe Cache Film (2024)/Probe.Cache.Film.2024.mkv"
	abs := filepath.Join(f.root.Path, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(abs), 0o755); err != nil {
		t.Fatal(err)
	}
	write := func(data string, mtime time.Time) libraryscan.Entry {
		t.Helper()
		if err := os.WriteFile(abs, []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(abs, mtime, mtime); err != nil {
			t.Fatal(err)
		}
		dir, err := os.OpenRoot(f.root.Path)
		if err != nil {
			t.Fatal(err)
		}
		defer dir.Close()
		entry, present, err := libraryscan.Stat(dir, rel)
		if err != nil || !present {
			t.Fatalf("stat = %v, %v", present, err)
		}
		return entry
	}
	prober := &fakeProber{info: &libraryscan.MediaInfo{Width: 1920, Height: 1080, Codec: "hevc", HDR: "HDR10",
		AudioStreams: []libraryscan.AudioStream{{Index: 1, Codec: "eac3", Channels: 6, Language: "eng"}}}}
	f.core.scans.SetProber(prober)
	entry := write("first", time.Unix(1_800_000_000, 0))

	for range 3 {
		info, err := f.core.probeFile(f.ctx, f.root, entry)
		if err != nil || info.HDR != "HDR10" || len(info.AudioStreams) != 1 || info.AudioStreams[0].Channels != 6 {
			t.Fatalf("probe = %+v, %v", info, err)
		}
	}
	if len(prober.paths) != 1 {
		t.Fatalf("probed %d times, want once", len(prober.paths))
	}

	// A node without ffprobe reads the cached result.
	f.core.scans.SetProber(nil)
	if info, err := f.core.probeFile(f.ctx, f.root, entry); err != nil || info.Codec != "hevc" {
		t.Fatalf("cached read without prober = %+v, %v", info, err)
	}
	f.core.scans.SetProber(prober)

	// New content has a new ContentKey and is probed.
	changed := write("second, longer", time.Unix(1_800_000_100, 0))
	if _, err := f.core.probeFile(f.ctx, f.root, changed); err != nil || len(prober.paths) != 2 {
		t.Fatalf("changed file: probes=%d, %v", len(prober.paths), err)
	}

	// A result from an older prober version is stale: the next read probes
	// again and replaces it in place.
	if n, err := f.core.store.Catalog.ProbeResult.Update().SetSchemaVersion(libraryscan.ProbeSchemaVersion - 1).Save(f.ctx); err != nil || n != 2 {
		t.Fatalf("aged %d rows, %v", n, err)
	}
	prober.info = &libraryscan.MediaInfo{Width: 3840, Height: 2160, Codec: "hevc"}
	if info, err := f.core.probeFile(f.ctx, f.root, changed); err != nil || info.Width != 3840 || len(prober.paths) != 3 {
		t.Fatalf("stale re-probe = %+v, probes=%d, %v", info, len(prober.paths), err)
	}
	rows, err := f.core.store.Catalog.ProbeResult.Query().Where(proberesult.SchemaVersionEQ(libraryscan.ProbeSchemaVersion)).Count(f.ctx)
	if err != nil || rows != 1 {
		t.Fatalf("current rows = %d, %v", rows, err)
	}
	if total, _ := f.core.store.Catalog.ProbeResult.Query().Count(f.ctx); total != 2 {
		t.Fatalf("rows = %d, want 2", total)
	}
}
