package notify

// Media-server refresh drivers (IMP-078) against fixture HTTP servers; no
// live Plex, Jellyfin, Emby or Kodi server is involved.

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationdelivery"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/notificationtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestMapPath(t *testing.T) {
	mappings := []contract.PathMapping{{From: "/media", To: "/data"}, {From: "/media/tv/", To: `D:\TV`}}
	for in, want := range map[string]string{
		"/media/movies/A (2024)/a.mkv": "/data/movies/A (2024)/a.mkv",
		"/media/tv/Show/S01/e1.mkv":    `D:\TV\Show\S01\e1.mkv`,
		"/mediaextra/x.mkv":            "/mediaextra/x.mkv",
		"/media":                       "/data",
	} {
		if got := mapPath(mappings, in); got != want {
			t.Errorf("mapPath(%q) = %q, want %q", in, got, want)
		}
	}
	items := mapped(nil, []contract.RefreshPath{{Path: "/a/x.mkv", Deleted: true}, {Path: "/a/x.mkv"}, {Path: "/a/y.mkv"}})
	if !reflect.DeepEqual(items, []refreshItem{{path: "/a/x.mkv"}, {path: "/a/y.mkv"}}) || !reflect.DeepEqual(folders(items), []string{"/a"}) {
		t.Fatalf("mapped = %+v", items)
	}
	if err := ValidatePathMappings(notificationtarget.ImplPlex, []contract.PathMapping{{From: "relative", To: "/x"}}); err == nil {
		t.Fatal("relative mapping accepted")
	}
	if err := ValidatePathMappings(notificationtarget.ImplSlack, mappings); err == nil {
		t.Fatal("mapping accepted for a message driver")
	}
	if err := ValidatePathMappings(notificationtarget.ImplKodi, []contract.PathMapping{{From: "/media", To: `\\nas\media`}}); err != nil {
		t.Fatal(err)
	}
}

type mediaRequest struct {
	method, path, query string
	header              http.Header
	body                map[string]any
}

// mediaServer answers like Plex, Jellyfin/Emby and Kodi do, recording requests.
func mediaServer(t *testing.T) (*httptest.Server, func() []mediaRequest) {
	t.Helper()
	var mu sync.Mutex
	var seen []mediaRequest
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		request := mediaRequest{method: r.Method, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone()}
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &request.body)
		}
		mu.Lock()
		seen = append(seen, request)
		mu.Unlock()
		switch {
		case r.URL.Path == "/plex/library/sections":
			_, _ = io.WriteString(w, `{"MediaContainer":{"Directory":[
				{"key":"1","Location":[{"path":"/data/movies"}]},{"key":"2","Location":[{"path":"/data/tv"}]}]}}`)
		case r.URL.Path == "/kodi/jsonrpc":
			_, _ = io.WriteString(w, `{"id":1,"jsonrpc":"2.0","result":"OK"}`)
		}
	}))
	t.Cleanup(server.Close)
	return server, func() []mediaRequest {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

func TestRefreshDrivers(t *testing.T) {
	server, seen := mediaServer(t)
	_, service, _ := openNotificationStore(t, t.TempDir(), Options{Instance: contract.Instance{Name: "local", URL: "http://localhost"}})
	mappings := []contract.PathMapping{{From: "/library", To: "/data"}}
	changes := []contract.RefreshPath{
		{Path: "/library/movies/Lantern Harbor (2024)/Lantern.Harbor.mkv"},
		{Path: "/library/movies/Lantern Harbor (2024)/Old.Lantern.Harbor.mkv", Deleted: true},
		{Path: "/library/tv/Show/Season 01/Show.S01E01.mkv"},
	}
	target := func(impl notificationtarget.Impl, path, token string) *ent.NotificationTarget {
		return &ent.NotificationTarget{ID: string(impl), Impl: impl, Urls: []string{server.URL + path}, AccessToken: token,
			Message: contract.Message{PathMappings: mappings}}
	}
	ctx := t.Context()

	result, err := service.sendRefresh(ctx, target(notificationtarget.ImplPlex, "/plex", "plex-token"), changes, false)
	requireOK(t, err)
	requests := seen()
	if result.status != notificationdelivery.StatusSent || len(requests) != 3 {
		t.Fatalf("plex = %+v, requests %+v", result, requests)
	}
	if requests[0].header.Get("X-Plex-Token") != "plex-token" || requests[1].path != "/plex/library/sections/1/refresh" ||
		!strings.Contains(requests[1].query, "path=%2Fdata%2Fmovies%2FLantern+Harbor+%282024%29") || requests[2].path != "/plex/library/sections/2/refresh" {
		t.Fatalf("plex requests = %+v", requests)
	}

	for _, impl := range []notificationtarget.Impl{notificationtarget.ImplJellyfin, notificationtarget.ImplEmby} {
		before := len(seen())
		result, err = service.sendRefresh(ctx, target(impl, "/jf", "api-key"), changes, false)
		requireOK(t, err)
		request := seen()[before]
		updates, _ := request.body["Updates"].([]any)
		if result.status != notificationdelivery.StatusSent || request.path != "/jf/Library/Media/Updated" || len(updates) != 3 {
			t.Fatalf("%s = %+v, %+v", impl, result, request)
		}
		if second := updates[1].(map[string]any); second["UpdateType"] != "Deleted" || second["Path"] != "/data/movies/Lantern Harbor (2024)/Old.Lantern.Harbor.mkv" {
			t.Fatalf("%s update = %v", impl, second)
		}
		auth := request.header.Get("X-Emby-Token")
		if impl == notificationtarget.ImplJellyfin {
			auth = request.header.Get("Authorization")
		}
		if !strings.Contains(auth, "api-key") {
			t.Fatalf("%s auth = %v", impl, request.header)
		}
	}

	before := len(seen())
	result, err = service.sendRefresh(ctx, target(notificationtarget.ImplKodi, "/kodi", "kodi:secret"), changes, false)
	requireOK(t, err)
	requests = seen()[before:]
	if result.status != notificationdelivery.StatusSent || len(requests) != 3 {
		t.Fatalf("kodi = %+v, %+v", result, requests)
	}
	if requests[0].body["method"] != "VideoLibrary.Scan" || requests[0].body["params"].(map[string]any)["directory"] != "/data/movies/Lantern Harbor (2024)/" ||
		requests[2].body["method"] != "VideoLibrary.Clean" || !strings.HasPrefix(requests[0].header.Get("Authorization"), "Basic ") {
		t.Fatalf("kodi requests = %+v", requests)
	}

	// A folder outside every Plex library fails without a refresh.
	before = len(seen())
	result, err = service.sendRefresh(ctx, target(notificationtarget.ImplPlex, "/plex", "plex-token"),
		[]contract.RefreshPath{{Path: "/elsewhere/x.mkv"}}, false)
	requireOK(t, err)
	if result.status != notificationdelivery.StatusFailed || result.failure != "no_matching_library" || len(seen()) != before+1 {
		t.Fatalf("unmatched plex = %+v", result)
	}
	// A test send only checks the connection.
	before = len(seen())
	result, err = service.sendRefresh(ctx, target(notificationtarget.ImplJellyfin, "/jf", "api-key"), nil, true)
	requireOK(t, err)
	if result.status != notificationdelivery.StatusSent || seen()[before].path != "/jf/System/Info" {
		t.Fatalf("test send = %+v", result)
	}
}

// TestRefreshBatchedThroughRoute publishes file events through the store:
// changes within the debounce reach Jellyfin as one deduplicated update, and
// an in-place import sends nothing.
func TestRefreshBatchedThroughRoute(t *testing.T) {
	server, seen := mediaServer(t)
	ctx := t.Context()
	db, service, _ := openNotificationStore(t, t.TempDir(), Options{Instance: contract.Instance{Name: "local", URL: "http://localhost"}})
	service.debounce = 500 * time.Millisecond
	requireOK(t, db.Catalog.RootFolder.Create().SetID("movies").SetPath("/library/movies").SetMediaKind(rootfolder.MediaKindMovie).SetMarker(uuid.New()).Exec(ctx))
	requireOK(t, db.Catalog.NotificationTarget.Create().SetID("jf").SetName("Jellyfin").SetImpl(notificationtarget.ImplJellyfin).
		SetUrls([]string{server.URL + "/jf"}).SetScriptArgs([]string{}).SetAccessToken("api-key").
		SetMessage(contract.Message{PathMappings: []contract.PathMapping{{From: "/library", To: "/data"}}}).Exec(ctx))
	requireOK(t, db.Catalog.NotificationSubscription.Create().SetTargetID("jf").SetEventPattern("file.*").SetFilter(contract.Filter{}).Exec(ctx))
	requireOK(t, db.Queue.Start(ctx))
	publish := func(kind, data string) {
		t.Helper()
		source := movieSource()
		source.Data = json.RawMessage(data)
		requireOK(t, db.Transact(ctx, func(tx *store.Tx) error { return tx.Publish(ctx, "notifications", kind, source) }))
	}
	publish(contract.FileImported, `{"file":{"id":"1","rootId":"movies","path":"A (2024)/A.mkv"},"source":"download","transferMethod":"hardlink"}`)
	publish(contract.FileImported, `{"file":{"id":"2","rootId":"movies","path":"B (2024)/B.mkv"},"source":"download","transferMethod":"move"}`)
	publish(contract.FileUpgraded, `{"file":{"id":"1","rootId":"movies","path":"A (2024)/A.mkv"},"retired":[{"id":"0","rootId":"movies","path":"A (2024)/A.old.mkv"}]}`)
	publish(contract.FileImported, `{"file":{"id":"3","rootId":"movies","path":"C (2024)/C.mkv"},"source":"rescan","transferMethod":"in_place","fromScan":true}`)
	// This pack completed after an earlier refresh claimed all its files.
	publish(contract.FileImported, `{"file":{"id":"4","rootId":"movies","path":"Earlier/Season 01/E01.mkv"},"pack":{"series":"Earlier"},"source":"download","transferMethod":"hardlink"}`)
	await(t, func() bool {
		rows, err := db.Catalog.NotificationDelivery.Query().All(ctx)
		if err != nil || len(rows) != 3 {
			return false
		}
		for _, row := range rows {
			if row.FinishedAt == nil {
				return false
			}
		}
		return true
	})
	time.Sleep(200 * time.Millisecond) // let any duplicate job run
	var posts []mediaRequest
	for _, request := range seen() {
		if request.method == http.MethodPost {
			posts = append(posts, request)
		}
	}
	if len(posts) != 1 {
		t.Fatalf("posts = %+v, want one batch", posts)
	}
	var got []string
	for _, update := range posts[0].body["Updates"].([]any) {
		u := update.(map[string]any)
		got = append(got, u["UpdateType"].(string)+" "+u["Path"].(string))
	}
	want := []string{"Modified /data/movies/A (2024)/A.mkv", "Modified /data/movies/B (2024)/B.mkv", "Deleted /data/movies/A (2024)/A.old.mkv"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("updates = %v, want %v", got, want)
	}
	sent, err := db.Catalog.NotificationDelivery.Query().Where(notificationdelivery.StatusEQ(notificationdelivery.StatusSent)).Count(ctx)
	requireOK(t, err)
	if sent != 3 {
		t.Fatalf("sent deliveries = %d, want 3", sent)
	}
}

func TestPackRefreshRetriesAfterRestart(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			database := store.DatabaseConfig{}
			if engine == "postgres" {
				database = store.PostgreSQL(storetest.PostgresDSN(t))
			}
			const folder = "/media/Harbor Signal"
			var unavailable atomic.Bool
			unavailable.Store(true)
			var attempts, refreshed, messages atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/hook":
					messages.Add(1)
				case "/Library/Media/Updated":
					attempts.Add(1)
					var body struct {
						Updates []struct{ Path, UpdateType string }
					}
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Updates) != 1 ||
						body.Updates[0].Path != folder || body.Updates[0].UpdateType != "Modified" {
						t.Errorf("pack refresh payload = %+v, %v", body, err)
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					if unavailable.Load() {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					refreshed.Add(1)
				default:
					t.Errorf("unexpected refresh request %s", r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			}))
			t.Cleanup(server.Close)
			ctx, dir := t.Context(), t.TempDir()
			options := Options{Instance: contract.Instance{Name: "fixture"}, NodeID: "pack-notify-test"}
			db, service, stop := openNotificationStoreConfigured(t, dir, options, database)
			service.debounce = time.Millisecond
			requireOK(t, db.Catalog.RootFolder.Create().SetID("tv").SetPath("/library").SetMediaKind(rootfolder.MediaKindTv).SetMarker(uuid.New()).Exec(ctx))
			requireOK(t, db.Catalog.NotificationTarget.Create().SetID("jf").SetName("Jellyfin").SetImpl(notificationtarget.ImplJellyfin).
				SetUrls([]string{server.URL}).SetScriptArgs([]string{}).SetAccessToken("fixture-key").
				SetMessage(contract.Message{PathMappings: []contract.PathMapping{{From: "/library", To: "/media"}}}).Exec(ctx))
			requireOK(t, db.Catalog.NotificationSubscription.Create().SetTargetID("jf").SetEventPattern("file.*").SetFilter(contract.Filter{}).Exec(ctx))
			createWebhook(t, db, "hook", server.URL+"/hook", "fixture-secret", "*")
			source := contract.Source{
				Actor:   contract.Actor{Type: "system", ID: "download"},
				Subject: contract.Subject{Kind: "tv", ID: "1"},
				Data:    json.RawMessage(`{"file":{"rootId":"tv","path":"Harbor Signal/Season 01/E01.mkv"},"seriesFolder":{"rootId":"tv","path":"Harbor Signal"},"transferMethod":"hardlink"}`),
			}
			requireOK(t, db.Transact(ctx, func(tx *store.Tx) error {
				return tx.Publish(ctx, "notifications", contract.FileImported, source)
			}))
			if attempts.Load() != 0 {
				t.Fatal("publishing the import called the media server")
			}
			requireOK(t, db.Queue.Start(ctx))
			var deliveryJob int64
			await(t, func() bool {
				row, err := db.Catalog.NotificationDelivery.Query().Where(notificationdelivery.TargetIDEQ("jf")).Only(ctx)
				if err != nil || row.Status != notificationdelivery.StatusRetrying {
					return false
				}
				jobs, err := db.Queue.JobList(ctx, river.NewJobListParams().Kinds(deliverArgs{}.Kind()).States(rivertype.JobStateScheduled))
				requireOK(t, err)
				if len(jobs.Jobs) == 1 {
					deliveryJob = jobs.Jobs[0].ID
				}
				return deliveryJob != 0 && messages.Load() == 1
			})
			stop()
			unavailable.Store(false)
			db, service, stop = openNotificationStoreConfigured(t, dir, options, database)
			service.now = func() time.Time { return time.Now().Add(61 * time.Second) }
			_, err := db.Queue.JobRetry(ctx, deliveryJob)
			requireOK(t, err)
			requireOK(t, db.Queue.Start(ctx))
			await(t, func() bool {
				row, err := db.Catalog.NotificationDelivery.Query().Where(notificationdelivery.TargetIDEQ("jf")).Only(ctx)
				return err == nil && row.Status == notificationdelivery.StatusSent && row.Attempt == 2
			})
			stop()
			if attempts.Load() != 2 || refreshed.Load() != 1 || messages.Load() != 1 {
				t.Fatalf("refresh attempts/successes = %d/%d, messages = %d", attempts.Load(), refreshed.Load(), messages.Load())
			}
		})
	}
}
