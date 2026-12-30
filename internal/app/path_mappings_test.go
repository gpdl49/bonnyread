package app

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path"
	"path/filepath"
	"testing"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// remoteRoot is where the synthetic clients see the download root.
const remoteRoot = "/client/downloads"

func TestTorrentClientLifecycleThroughPathMapping(t *testing.T) {
	forEachClient(t, func(t *testing.T, db store.DatabaseConfig, open func(string) clientFake) {
		h := newClientHarness(t, db, func(string) clientFake { return open(remoteRoot) }, nil)
		if _, err := h.app.ReplaceDownloadPathMappings(h.ctx, gen.DownloadPathMappings{Items: []gen.DownloadPathMapping{
			{Client: gen.DownloadPathMappingClientTorrent, RemotePrefix: remoteRoot, LocalPrefix: h.app.downloadDir},
			// A mapping for the other client must not apply.
			{Client: gen.DownloadPathMappingClientNzbfast, RemotePrefix: "/", LocalPrefix: "/unused"},
		}}); err != nil {
			t.Fatal(err)
		}
		h.start()
		h.waitPhase(download.PhaseDownloading, "torrent_pending")
		if got, want := h.fake.savePath(), path.Join(remoteRoot, qbittorrent.Category, h.id); got != want {
			t.Fatalf("save path sent to the client = %q, want %q", got, want)
		}
		payload := h.finish()
		h.waitPhase(download.PhaseImported, "")
		assertFile(t, payload, true)
		if adds, _ := h.fake.writes(); adds != 1 {
			t.Fatalf("adds = %d", adds)
		}
	})
}

func TestDownloadPathMappingsValidateAndRoundTrip(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, db store.DatabaseConfig) {
		config := indexerTestConfig(t)
		config.Database = db
		app := openTestApp(t, config)
		ctx := t.Context()
		for name, items := range map[string][]gen.DownloadPathMapping{
			"relative":       {{Client: "torrent", RemotePrefix: "downloads", LocalPrefix: "/srv"}},
			"dot segments":   {{Client: "torrent", RemotePrefix: "/downloads/../etc", LocalPrefix: "/srv"}},
			"windows remote": {{Client: "nzbfast", RemotePrefix: `D:\Downloads`, LocalPrefix: "/srv"}},
			"unknown client": {{Client: "sabnzbd", RemotePrefix: "/downloads", LocalPrefix: "/srv"}},
			"duplicate local": {
				{Client: "torrent", RemotePrefix: "/a", LocalPrefix: "/srv"},
				{Client: "torrent", RemotePrefix: "/b", LocalPrefix: "/srv/"},
			},
		} {
			_, err := app.ReplaceDownloadPathMappings(ctx, gen.DownloadPathMappings{Items: items})
			var problem *httpapi.Problem
			if !errors.As(err, &problem) || problem.Status != http.StatusUnprocessableEntity {
				t.Errorf("%s: err = %v, want 422", name, err)
			}
		}
		saved, err := app.ReplaceDownloadPathMappings(ctx, gen.DownloadPathMappings{Items: []gen.DownloadPathMapping{
			{Client: "nzbfast", RemotePrefix: "/downloads/", LocalPrefix: "/srv/usenet"},
			{Client: "torrent", RemotePrefix: "/data", LocalPrefix: "/srv/data"},
			{Client: "torrent", RemotePrefix: "/data/fast", LocalPrefix: "/fast"},
			// The same prefixes may repeat across clients.
			{Client: "nzbfast", RemotePrefix: "/data", LocalPrefix: "/srv/data"},
		}})
		if err != nil {
			t.Fatal(err)
		}
		want := []gen.DownloadPathMapping{
			{Client: "nzbfast", RemotePrefix: "/downloads", LocalPrefix: "/srv/usenet"},
			{Client: "nzbfast", RemotePrefix: "/data", LocalPrefix: "/srv/data"},
			{Client: "torrent", RemotePrefix: "/data", LocalPrefix: "/srv/data"},
			{Client: "torrent", RemotePrefix: "/data/fast", LocalPrefix: "/fast"},
		}
		got, err := app.GetDownloadPathMappings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, body := range []gen.DownloadPathMappings{saved, got} {
			if len(body.Items) != len(want) {
				t.Fatalf("mappings = %+v", body.Items)
			}
			for i := range want {
				if body.Items[i] != want[i] {
					t.Fatalf("mapping %d = %+v, want %+v", i, body.Items[i], want[i])
				}
			}
		}
		paths, err := torrenttransport.LoadPathMap(ctx, app.store.Catalog, torrenttransport.PathClientTorrent)
		if err != nil {
			t.Fatal(err)
		}
		if got := paths.ToLocal("/data/fast/x"); got != "/fast/x" {
			t.Fatalf("longest prefix: %q", got)
		}
		if _, err := app.ReplaceDownloadPathMappings(ctx, gen.DownloadPathMappings{Items: []gen.DownloadPathMapping{}}); err != nil {
			t.Fatal(err)
		}
		if got, err := app.GetDownloadPathMappings(ctx); err != nil || len(got.Items) != 0 {
			t.Fatalf("after clearing: %+v, %v", got, err)
		}
	})
}

// TestNZBFastPathMapping checks that NZBFast settings are verified against the
// remote form of the download root and that storage is read back as a local
// path.
func TestNZBFastPathMapping(t *testing.T) {
	config := indexerTestConfig(t)
	app := openTestApp(t, config)
	ctx := t.Context()
	const marker = "01890a5d-ac96-774b-bcce-b302099a8057"
	remoteOut := "/nzbfast/out"
	settings := map[string]any{
		"auto_rename": false, "rename_junk": false, "rename_media_only": false, "rename_from_nzb": false,
		"early_file_publish": false, "write_through": false, "heal_auto": false, "refeed_nzb": false,
		"alt_auto_search": false, "alt_auto_switch": false, "identity_lookup": false, "index_enabled": false,
		"spot_enabled": false, "watchlist_external": false, "smart_folders": []string{}, "library_cats": []string{},
		"move_completed": "", "move_completed_cats": "", "write_through_cats": "", "pre_queue_script": "", "script": "",
		"dupe_scope": "exact", "dupe_action": "pause", "history_keep_count": 0, "history_keep_secs": 0,
		"out_dir":  remoteOut,
		"cat_meta": map[string]any{nzbfast.Category: map[string]any{"dir": nzbfast.Category, "nzb_name": false}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body any
		switch r.URL.Query().Get("mode") {
		case "version":
			body = map[string]string{"nzbfast": nzbfast.Version}
		case "get_config":
			body = map[string]any{"config": map[string]any{"nzbfast": settings}}
		case "queue":
			body = map[string]any{"queue": map[string]any{"slots": []any{}, "noofslots": 0, "noofslots_total": 0}}
		case "history":
			storage := path.Join(remoteOut, nzbfast.Category, marker)
			body = map[string]any{"history": map[string]any{"noofslots": 1, "slots": []any{map[string]any{
				"nzo_id": "nzo-1", "name": marker, "status": "Completed", "storage": storage,
				"move_pending": false, "move_failed": "", "move_split": "", "password_required": false,
				"unpack_blocked_by": "", "auto_retry_at": nil,
			}}}}
		default:
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(body)
	}))
	defer server.Close()
	client, err := nzbfast.New(server.URL, "fixture-downloader-key")
	if err != nil {
		t.Fatal(err)
	}
	mapped := torrenttransport.MappedNZBFast{Client: client, Catalog: app.store.Catalog}
	if err := mapped.Verify(ctx, app.downloadDir); err == nil {
		t.Fatal("verified an unmapped download root against another output directory")
	}
	if _, err := app.ReplaceDownloadPathMappings(ctx, gen.DownloadPathMappings{Items: []gen.DownloadPathMapping{
		{Client: "nzbfast", RemotePrefix: remoteOut, LocalPrefix: app.downloadDir},
	}}); err != nil {
		t.Fatal(err)
	}
	if err := mapped.Verify(ctx, app.downloadDir); err != nil {
		t.Fatalf("mapped verify: %v", err)
	}
	observation, err := mapped.Observe(ctx, marker, "")
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(app.downloadDir, nzbfast.Category, marker); observation.Phase != "importing" || observation.Storage != want {
		t.Fatalf("observation = %+v, want storage %q", observation, want)
	}
}
