package app

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/fixture"
)

func TestLibraryAdoptionOverHTTP(t *testing.T) {
	ctx := t.Context()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := func(rel string) string { return filepath.Join(base, rel) }
	for _, dir := range []string{"downloads", "library", "existing", "existing/arrival", "existing/duplicate", "existing/local", "existing/plex"} {
		if err := os.Mkdir(path(dir), 0755); err != nil {
			t.Fatal(err)
		}
	}
	video, err := os.ReadFile("../platform/fixture/lantern-harbor.mp4")
	if err != nil {
		t.Fatal(err)
	}
	const mainMedia = "existing/arrival/Arrival.2016.2160p.mp4"
	files := map[string][]byte{
		"owner":                      []byte("fixture testing password"),
		mainMedia:                    video,
		"existing/arrival/movie.nfo": []byte(`<movie><title>Arrival</title><year>2016</year><uniqueid type="tmdb" default="true">329865</uniqueid><uniqueid type="imdb">tt2543164</uniqueid></movie>`),
		"existing/arrival/Arrival.2016.2160p.en.srt": []byte("1\n00:00:01,000 --> 00:00:02,000\nHello\n"),
		"existing/arrival/poster.jpg":                []byte("fixture poster"),
		"existing/duplicate/Arrival (2016).mp4":      video,
		"existing/duplicate/movie.nfo":               []byte(`<movie><uniqueid type="imdb">tt2543164</uniqueid></movie>`),
		"existing/local/Local.Movie.1999.720p.mp4":   video,
		"existing/plex/Another.Movie.2004.mp4":       video,
		"existing/plex/.plexmatch":                   []byte("Title: Another Movie\nYear: 2004\nIMDbId: 0395177\n"),
		"downloads/downloading.mp4":                  video,
		"existing/unreadable.mp4":                    video,
	}
	before := make(map[string]os.FileInfo)
	for rel, contents := range files {
		if err := os.WriteFile(path(rel), contents, 0444); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path(rel))
		if err != nil {
			t.Fatal(err)
		}
		before[rel] = info
	}
	if err := os.Chmod(path("owner"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path("existing/unreadable.mp4"), 0); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(path("downloads"), path("existing/linked-downloads")); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(path("downloads/downloading.mp4"), path("existing/download-alias.mp4")); err != nil {
		t.Fatal(err)
	}

	provider := httptest.NewUnstartedServer(nil)
	origin := &url.URL{Scheme: "http", Host: provider.Listener.Addr().String()}
	provider.Config.Handler = fixture.HTTP(origin, "fixture-key")
	provider.Start()
	t.Cleanup(provider.Close)

	config := Config{
		StateDir: path("state"), DownloadDir: path("downloads"), LibraryDir: path("library"),
		AdoptionRoots: []string{path("existing")},
		IndexerOrigin: origin.String(), IndexerKey: "fixture-key",
		NZBFastOrigin: "http://127.0.0.1:1", NZBFastKey: "fixture-downloader-key",
		OwnerName: "fixture-owner", OwnerPasswordFile: path("owner"),
	}
	core, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = core.Close() })
	handler, err := httpapi.New(core, "https://bonnyread.example")
	if err != nil {
		t.Fatal(err)
	}
	var cookie *http.Cookie
	request := func(route string, body any, status int) []byte {
		t.Helper()
		var raw []byte
		var err error
		if body != nil {
			raw, err = json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
		}
		r := httptest.NewRequest(http.MethodPost, "/api/v1/"+route, bytes.NewReader(raw))
		r.Header.Set("Origin", "https://bonnyread.example")
		if body != nil {
			r.Header.Set("Content-Type", "application/json")
		}
		if cookie != nil {
			r.AddCookie(cookie)
		}
		r.Header.Set("Idempotency-Key", "test-"+strings.ReplaceAll(route, "/", "-"))
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != status {
			t.Fatalf("%s got %d, want %d: %s", route, w.Code, status, w.Body)
		}
		if route == "auth/login" {
			cookie = w.Result().Cookies()[0]
		}
		return w.Body.Bytes()
	}
	const scanRoute, confirmRoute = "library/adoption/scan", "library/adoption/confirm"
	request(scanRoute, nil, 401)
	request(confirmRoute, gen.LibraryAdoptionConfirmation{CandidateId: "bogus", Title: "Movie", Year: 2004, Slot: "1080p"}, 401)
	request("auth/login", map[string]string{"username": "fixture-owner", "password": "fixture testing password"}, 204)

	scan := func() gen.LibraryAdoptionScan {
		t.Helper()
		var result gen.LibraryAdoptionScan
		if err := json.Unmarshal(request(scanRoute, nil, 200), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	first := scan()
	if len(first.Candidates) != 4 || len(first.Issues) != 3 {
		t.Fatalf("unexpected scan: %+v", first)
	}
	for index, entry := range scan().Candidates {
		if entry.Id != first.Candidates[index].Id {
			t.Fatal("candidate IDs changed between scans")
		}
	}
	for _, issue := range first.Issues {
		want := map[string]string{
			"linked-downloads": "symlink", "download-alias.mp4": "excluded_alias", "unreadable.mp4": "unreadable_file",
		}
		if issue.Code != want[issue.Path] {
			t.Fatalf("unexpected scan issue: %+v", issue)
		}
	}
	byFolder := make(map[string]gen.LibraryAdoptionCandidate)
	for _, candidate := range first.Candidates {
		byFolder[filepath.Dir(candidate.Path)] = candidate
	}
	arrival := byFolder["arrival"]
	if arrival.MetadataId == nil || *arrival.MetadataId != "tmdb:329865" || arrival.Match != gen.ExternalId || arrival.Slot != "2160p" || len(arrival.Extras) != 3 {
		t.Fatalf("incorrect Arrival proposal: %+v", arrival)
	}
	plex := byFolder["plex"]
	if plex.MetadataId == nil || *plex.MetadataId != "imdb:tt0395177" || plex.Match != gen.ExternalId {
		t.Fatalf("incorrect .plexmatch proposal: %+v", plex)
	}
	local := byFolder["local"]
	if local.Match != gen.TitleOnly || local.MetadataId != nil || local.Slot != "720p" {
		t.Fatalf("incorrect title-only proposal: %+v", local)
	}

	operator := gen.LibraryAdoptionConfirmation{CandidateId: arrival.Id, Title: "Arrival", Year: 2016, Slot: "1080p"}
	invalid := "tmdb:123"
	operator.MetadataId = &invalid
	request(confirmRoute, operator, 422)
	operator.MetadataId = nil

	// Force the last step to fail and verify the item, files and extras roll back.
	if _, err := core.store.State.DB.ExecContext(ctx, `CREATE TRIGGER test_event_failure BEFORE INSERT ON events BEGIN SELECT RAISE(ABORT, 'fixture event failure'); END`); err != nil {
		t.Fatal(err)
	}
	failed := httptest.NewRequest(http.MethodPost, "/api/v1/"+confirmRoute, strings.NewReader(`{"candidateId":"`+arrival.Id+`","title":"Arrival","year":2016,"slot":"1080p"}`))
	failed.Header.Set("Origin", "https://bonnyread.example")
	failed.Header.Set("Content-Type", "application/json")
	failed.AddCookie(cookie)
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, failed)
	if w.Code < 400 {
		t.Fatalf("event failure returned success: %s", w.Body)
	}
	for _, table := range []string{"items", "title_slots", "item_slots", "catalog_files", "catalog_file_extras", "events"} {
		var n int
		if err := core.store.State.DB.QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("rows survived transaction failure (%s): %d, %v", table, n, err)
		}
	}
	if _, err := core.store.State.DB.ExecContext(ctx, "DROP TRIGGER test_event_failure"); err != nil {
		t.Fatal(err)
	}

	response := request(confirmRoute, operator, 200)
	if repeated := request(confirmRoute, operator, 200); !bytes.Equal(response, repeated) {
		t.Fatalf("repeat changed response: %s / %s", response, repeated)
	}
	var item gen.Item
	if err := json.Unmarshal(response, &item); err != nil {
		t.Fatal(err)
	}
	if item.Monitored || item.Slot != operator.Slot || item.SlotPath == nil || *item.SlotPath != path("existing/arrival") || len(item.Files) != 1 {
		t.Fatalf("incorrect placement: %s", response)
	}
	file := item.Files[0]
	if file.Source != "library_import" || file.Transfer == nil || *file.Transfer != "in_place" || file.RootId == nil || *file.RootId != arrival.RootId || file.Path != arrival.Path || file.Extras == nil {
		t.Fatalf("incorrect media record: %s", response)
	}
	for _, extra := range *file.Extras {
		if extra.Managed != (extra.Kind == "subtitle") {
			t.Fatalf("incorrect extra: %+v", extra)
		}
	}
	if count, err := core.store.Catalog.Event.Query().Count(ctx); err != nil || count != 1 {
		t.Fatalf("repeat emitted an event: count=%d, err=%v", count, err)
	}
	if len(scan().Candidates) != 3 {
		t.Fatal("the adopted path remained in the scan")
	}
	duplicate := byFolder["duplicate"]
	request(confirmRoute, gen.LibraryAdoptionConfirmation{CandidateId: duplicate.Id, Title: "Arrival", Year: 2016, Slot: "2160p"}, 409)
	operator.Slot = "720p"
	request(confirmRoute, operator, 409)

	// A changed sidecar invalidates the reviewed token even if its byte count is stable.
	p := path("existing/plex/.plexmatch")
	if err := os.Chmod(p, 0644); err != nil {
		t.Fatal(err)
	}
	contents := []byte(strings.Replace(string(files["existing/plex/.plexmatch"]), "0395177", "0395178", 1))
	if err := os.WriteFile(p, contents, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(p, time.Now(), before["existing/plex/.plexmatch"].ModTime()); err != nil {
		t.Fatal(err)
	}
	stale := request(confirmRoute, gen.LibraryAdoptionConfirmation{CandidateId: plex.Id, Title: plex.Title, Year: plex.Year, Slot: plex.Slot}, 409)
	var staleProblem gen.Problem
	if err := json.Unmarshal(stale, &staleProblem); err != nil || staleProblem.Code != gen.StaleCandidate {
		t.Fatalf("stale confirmation response: %s", stale)
	}
	delete(files, "existing/plex/.plexmatch")

	localInput := gen.LibraryAdoptionConfirmation{CandidateId: local.Id, Title: "Operator Title", Year: local.Year, Slot: local.Slot}
	request(confirmRoute, localInput, 200)
	if err := core.Close(); err != nil {
		t.Fatal(err)
	}
	core, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	handler, err = httpapi.New(core, "https://bonnyread.example")
	if err != nil {
		t.Fatal(err)
	}
	operator.Slot = "1080p"
	if repeated := request(confirmRoute, operator, 200); !bytes.Equal(response, repeated) {
		t.Fatalf("repeat changed after restart: %s / %s", response, repeated)
	}
	request("searches", gen.ItemTarget{ItemId: item.Id}, 409)
	adoptedID, err := strconv.ParseInt(item.Id, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	if err := core.store.Catalog.Search.Create().SetID("00000000-0000-0000-0000-000000000001").SetItemID(adoptedID).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	request("searches/00000000-0000-0000-0000-000000000001/results/old-release/grab", nil, 409)
	request("library/reindex", nil, 404)
	request("items", map[string]string{"metadataId": "fixture:lantern-harbor"}, 201)
	request("library/reindex", nil, 202)

	if err := os.Mkdir(path("existing/catalog"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path("existing/catalog/Misnamed.2021.mp4"), video, 0444); err != nil {
		t.Fatal(err)
	}
	catalogNFO := path("existing/catalog/movie.nfo")
	if err := os.WriteFile(catalogNFO, []byte(`<movie><uniqueid type="tmdb">987654321</uniqueid></movie>`), 0644); err != nil {
		t.Fatal(err)
	}
	findCatalog := func() gen.LibraryAdoptionCandidate {
		t.Helper()
		for _, candidate := range scan().Candidates {
			if filepath.Dir(candidate.Path) == "catalog" {
				return candidate
			}
		}
		t.Fatal("catalog candidate not returned")
		return gen.LibraryAdoptionCandidate{}
	}
	if proposal := findCatalog(); proposal.Title != "Lantern Harbor" || proposal.Year != 2024 {
		t.Fatalf("exact catalog ID did not resolve the proposal: %+v", proposal)
	}
	if err := os.WriteFile(catalogNFO, []byte(`<movie><uniqueid type="tmdb">987654321</uniqueid><uniqueid type="tmdb">987654322</uniqueid></movie>`), 0644); err != nil {
		t.Fatal(err)
	}
	ambiguous := findCatalog()
	if ambiguous.Match != gen.Ambiguous || ambiguous.MetadataId != nil || ambiguous.MetadataIds == nil ||
		!slices.Equal(*ambiguous.MetadataIds, []string{"tmdb:987654321", "tmdb:987654322"}) {
		t.Fatalf("unexpected ID options for ambiguous candidate: %+v", ambiguous)
	}
	selectID := (*ambiguous.MetadataIds)[1]
	confirmation := gen.LibraryAdoptionConfirmation{CandidateId: ambiguous.Id, Title: "Operator Review", Year: 2021, Slot: ambiguous.Slot}
	request(confirmRoute, confirmation, 422)
	confirmation.MetadataId = &selectID
	request(confirmRoute, confirmation, 200)

	for rel, expected := range files {
		if rel == "existing/unreadable.mp4" {
			continue
		}
		data, err := os.ReadFile(path(rel))
		if err != nil || !bytes.Equal(expected, data) {
			t.Fatalf("file changed during adoption: %s: %v", rel, err)
		}
		after, err := os.Stat(path(rel))
		info := before[rel]
		if err != nil || !os.SameFile(info, after) || !info.ModTime().Equal(after.ModTime()) {
			t.Fatalf("file was replaced or its mtime changed: %s: %v", rel, err)
		}
	}
}
