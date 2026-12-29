package mappings

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mappingdataset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/scenemapping"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// fakeGitHub serves the GitHub API calls and raw files of a few
// single-file repositories. tamper replaces the raw bytes served.
type fakeGitHub struct {
	mu      sync.Mutex
	refs    map[string]string            // "owner/repo@ref" to commit
	files   map[string]map[string][]byte // commit to path to content
	tamper  []byte
	apiHits int
}

func newFakeGitHub() *fakeGitHub {
	return &fakeGitHub{refs: map[string]string{}, files: map[string]map[string][]byte{}}
}

func (f *fakeGitHub) publish(repo, ref, path string, content []byte) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	sum := sha256.Sum256(append([]byte(repo+ref+path), content...))
	commit := hex.EncodeToString(sum[:20])
	f.refs[repo+"@"+ref] = commit
	f.refs[repo+"@"+commit] = commit
	f.files[commit] = map[string][]byte{path: content}
	return commit
}

func rootOf(commit string) string { return strings.Repeat("e", 2) + commit[2:] }

func (f *fakeGitHub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/"), "/")
	if parts[0] == "repos" && len(parts) >= 4 {
		f.apiHits++
		repo := parts[1] + "/" + parts[2]
		switch {
		case parts[3] == "commits":
			commit, ok := f.refs[repo+"@"+r.URL.Query().Get("sha")]
			if !ok {
				http.Error(w, "no commit", http.StatusUnprocessableEntity)
				return
			}
			json.NewEncoder(w).Encode([]map[string]any{{"sha": commit, "commit": map[string]any{"tree": map[string]string{"sha": rootOf(commit)}}}})
		case len(parts) == 6 && parts[3] == "git" && parts[4] == "trees":
			for commit, files := range f.files {
				if rootOf(commit) != parts[5] {
					continue
				}
				var tree []map[string]string
				for path, content := range files {
					tree = append(tree, map[string]string{"path": path, "type": "blob", "mode": "100644", "sha": feed.BlobID(content)})
				}
				json.NewEncoder(w).Encode(map[string]any{"tree": tree})
				return
			}
			http.NotFound(w, r)
		default:
			http.NotFound(w, r)
		}
		return
	}
	if len(parts) >= 4 {
		if files, ok := f.files[parts[2]]; ok {
			if content, ok := files[strings.Join(parts[3:], "/")]; ok {
				if f.tamper != nil {
					content = f.tamper
				}
				w.Write(content)
				return
			}
		}
	}
	http.NotFound(w, r)
}

func testUpdater(t *testing.T, db *store.Store, srv *httptest.Server) *Updater {
	client, err := httpx.New(httpx.Policy{Purpose: "mappings", Host: "test", Class: httpx.AdminConfigured, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return &Updater{Store: db, Fetcher: func(context.Context) (Fetcher, error) {
		return Fetcher{API: client, Raw: client, APIOrigin: srv.URL, RawOrigin: srv.URL}, nil
	}}
}

func eachEngine(t *testing.T, run func(t *testing.T, db *store.Store)) {
	t.Run("sqlite", func(t *testing.T) {
		db, err := store.Open(t.Context(), t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		run(t, db)
	})
	t.Run("postgres", func(t *testing.T) {
		config, err := store.ParseDatabaseConfig(storetest.PostgresDSN(t))
		if err != nil {
			t.Fatal(err)
		}
		db, err := store.OpenConfigured(t.Context(), t.TempDir(), config, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { db.Close() })
		run(t, db)
	})
}

const sceneRepo = "https://github.com/example/scene-mappings"

var sceneFile = []byte(`{
  "mappings": [
    {"tvdb_id": 900001, "title": "Kaiju Gakuen", "search_term": "Kaiju Gakuen TV"},
    {"tvdb_id": 900001, "title": "Kaiju Academy 2nd Season", "season": 1, "scene_season": 2, "search_mode": "title"},
    {"tvdb_id": 900099, "title": "Not In Library"}
  ],
  "daily": [900005]
}`)

var fribbFile = []byte(`[{"anidb_id": 101, "mal_id": 301, "anilist_id": 201, "tvdb_id": 900001, "season": {"tvdb": 1}, "themoviedb_id": {"tv": 401}},
 {"anidb_id": 102, "mal_id": 302, "tvdb_id": 900001, "season": {"tvdb": 2}}]`)

func projected(t *testing.T, db *store.Store, seriesID int64) map[string]string {
	t.Helper()
	rows, err := db.Catalog.AltTitle.Query().Where(alttitle.EntityIDEQ(seriesID), alttitle.SceneMappingIDNotNil()).All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, row := range rows {
		scope := "*"
		if row.SeasonScope != nil {
			scope = string(rune('0' + *row.SeasonScope))
		}
		if row.Source != alttitle.SourceSceneMapping {
			t.Fatalf("source = %s", row.Source)
		}
		out[row.Title] = string(row.Usage) + "/" + scope
	}
	return out
}

func suggestion(t *testing.T, db *store.Store, seriesID int64) string {
	t.Helper()
	info, err := db.Catalog.SeriesInfo.Get(t.Context(), seriesID)
	if err != nil {
		t.Fatal(err)
	}
	if info.SuggestedSeriesTypeOrigin == nil {
		return string(info.SuggestedSeriesType)
	}
	return string(info.SuggestedSeriesType) + "/" + string(*info.SuggestedSeriesTypeOrigin)
}

func TestUpdateAndProject(t *testing.T) {
	eachEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		gh := newFakeGitHub()
		srv := httptest.NewServer(gh)
		defer srv.Close()
		updater := testUpdater(t, db, srv)
		if err := EnsureDefaults(ctx, db.Catalog); err != nil {
			t.Fatal(err)
		}
		if err := EnsureDefaults(ctx, db.Catalog); err != nil { // idempotent
			t.Fatal(err)
		}
		series, err := db.CreateTVSeries(ctx, store.TVSeriesInput{TVDBID: 900001, Title: "Kaiju Academy"})
		if err != nil {
			t.Fatal(err)
		}
		daily, err := db.CreateTVSeries(ctx, store.TVSeriesInput{TVDBID: 900005, Title: "Nightly News"})
		if err != nil {
			t.Fatal(err)
		}

		// The scene dataset has no default repository.
		if _, err := updater.Update(ctx, SceneDatasetID); !errors.Is(err, ErrNotConfigured) {
			t.Fatalf("unconfigured = %v", err)
		}

		// Anime ids.
		fribbCommit := gh.publish("Fribb/anime-lists", "master", "anime-list-full.json", fribbFile)
		result, err := updater.Update(ctx, FribbDatasetID)
		if err != nil || !result.Changed || result.Records != 2 || result.Commit != fribbCommit {
			t.Fatalf("fribb = %+v, %v", result, err)
		}
		ids, err := AnimeIDs(ctx, db.Catalog, 900001)
		if err != nil || len(ids) != 2 || *ids[0].AnidbID != 101 || *ids[0].TvdbSeason != 1 || string(*ids[0].TmdbKind) != "tv" {
			t.Fatalf("anime ids = %v, %v", ids, err)
		}
		row, _ := db.Catalog.MappingDataset.Get(ctx, FribbDatasetID)
		sum := sha256.Sum256(fribbFile)
		if row.Sha256 != hex.EncodeToString(sum[:]) || row.Blob != feed.BlobID(fribbFile) || row.FetchedAt == nil || row.LastError != "" {
			t.Fatalf("row = %+v", row)
		}

		// An unchanged file is confirmed without a download.
		before := *row.FetchedAt
		time.Sleep(10 * time.Millisecond)
		if result, err := updater.Update(ctx, FribbDatasetID); err != nil || result.Changed {
			t.Fatalf("unchanged = %+v, %v", result, err)
		}
		row, _ = db.Catalog.MappingDataset.Get(ctx, FribbDatasetID)
		if !row.FetchedAt.After(before) {
			t.Fatalf("fetched_at not advanced: %v", row.FetchedAt)
		}

		// Bytes that are not the pinned blob are refused and recorded.
		gh.publish("Fribb/anime-lists", "master", "anime-list-full.json", append([]byte(" "), fribbFile...))
		gh.tamper = fribbFile
		if _, err := updater.Update(ctx, FribbDatasetID); !errors.Is(err, ErrBlob) {
			t.Fatalf("tampered = %v", err)
		}
		gh.tamper = nil
		row, _ = db.Catalog.MappingDataset.Get(ctx, FribbDatasetID)
		if row.LastError == "" || row.Commit != fribbCommit {
			t.Fatalf("failure not recorded: %+v", row)
		}

		// Scene mappings.
		if err := db.Catalog.MappingDataset.UpdateOneID(SceneDatasetID).SetRepoURL(sceneRepo).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		gh.publish("example/scene-mappings", "main", "scene-mappings.json", sceneFile)
		if result, err := updater.Update(ctx, SceneDatasetID); err != nil || result.Records != 3 {
			t.Fatalf("scene = %+v, %v", result, err)
		}
		want := map[string]string{"Kaiju Gakuen": "all/*", "Kaiju Gakuen TV": "search/*", "Kaiju Academy 2nd Season": "parse/1"}
		if got := projected(t, db, series.ID); !equalMaps(got, want) {
			t.Fatalf("projected = %v", got)
		}
		if got := suggestion(t, db, daily.ID); got != "daily/daily_list" {
			t.Fatalf("daily suggestion = %s", got)
		}
		// Projection is idempotent.
		if err := db.Transact(ctx, func(tx *store.Tx) error { return Project(ctx, tx.Catalog) }); err != nil {
			t.Fatal(err)
		}
		if n, _ := db.Catalog.AltTitle.Query().Where(alttitle.SceneMappingIDNotNil()).Count(ctx); n != 3 {
			t.Fatalf("projected rows = %d", n)
		}

		// A local mapping wins over the dataset one with the same term.
		var local *ent.SceneMapping
		err = db.Transact(ctx, func(tx *store.Tx) (err error) {
			local, err = CreateLocal(ctx, tx.Catalog, SceneRecord{TVDBID: 900001, Title: "KAIJU gakuen", SearchMode: SearchModeTitle})
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		want = map[string]string{"KAIJU gakuen": "parse/*", "Kaiju Academy 2nd Season": "parse/1"}
		if got := projected(t, db, series.ID); !equalMaps(got, want) {
			t.Fatalf("with local = %v", got)
		}
		// A dataset mapping cannot be deleted as local.
		datasetRow, _ := db.Catalog.SceneMapping.Query().Where(scenemapping.OriginEQ(scenemapping.OriginDataset)).First(ctx)
		if err := db.Transact(ctx, func(tx *store.Tx) error { return DeleteLocal(ctx, tx.Catalog, datasetRow.ID) }); !errors.Is(err, ErrNotLocal) {
			t.Fatalf("delete dataset = %v", err)
		}
		if err := db.Transact(ctx, func(tx *store.Tx) error { return DeleteLocal(ctx, tx.Catalog, local.ID) }); err != nil {
			t.Fatal(err)
		}
		want = map[string]string{"Kaiju Gakuen": "all/*", "Kaiju Gakuen TV": "search/*", "Kaiju Academy 2nd Season": "parse/1"}
		if got := projected(t, db, series.ID); !equalMaps(got, want) {
			t.Fatalf("after delete = %v", got)
		}
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			_, err := CreateLocal(ctx, tx.Catalog, SceneRecord{TVDBID: 900001, Title: "???"})
			return err
		}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("invalid local = %v", err)
		}

		// Disabling the dataset withdraws its titles and daily suggestion.
		if err := db.Catalog.MappingDataset.UpdateOneID(SceneDatasetID).SetEnabled(false).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if err := db.Transact(ctx, func(tx *store.Tx) error { return Project(ctx, tx.Catalog) }); err != nil {
			t.Fatal(err)
		}
		if got := projected(t, db, series.ID); len(got) != 0 {
			t.Fatalf("disabled = %v", got)
		}
		if got := suggestion(t, db, daily.ID); got != string(seriesinfo.SuggestedSeriesTypeStandard) {
			t.Fatalf("withdrawn suggestion = %s", got)
		}
		if _, err := updater.Update(ctx, SceneDatasetID); !errors.Is(err, ErrDisabled) {
			t.Fatalf("disabled update = %v", err)
		}

		// A pin with a wrong sha256 is refused.
		xmlFile := []byte(`<anime-list><anime anidbid="101" tvdbid="900001" defaulttvdbseason="1"/></anime-list>`)
		commit := gh.publish("Anime-Lists/anime-lists", "master", "anime-list.xml", xmlFile)
		if err := db.Catalog.MappingDataset.UpdateOneID(XMLDatasetID).SetFollow(false).SetPinnedCommit(commit).
			SetPinnedSha256(strings.Repeat("0", 64)).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := updater.Update(ctx, XMLDatasetID); !errors.Is(err, ErrSHA256) {
			t.Fatalf("sha256 pin = %v", err)
		}
		sum = sha256.Sum256(xmlFile)
		if err := db.Catalog.MappingDataset.UpdateOneID(XMLDatasetID).SetPinnedSha256(hex.EncodeToString(sum[:])).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if result, err := updater.Update(ctx, XMLDatasetID); err != nil || result.Records != 1 || result.Commit != commit {
			t.Fatalf("pinned = %+v, %v", result, err)
		}
		// A pinned commit the repository does not have fails.
		if err := db.Catalog.MappingDataset.UpdateOneID(XMLDatasetID).SetPinnedCommit(strings.Repeat("a", 40)).SetPinnedSha256("").Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := updater.Update(ctx, XMLDatasetID); err == nil {
			t.Fatal("unknown pin succeeded")
		}

		// Deleting a dataset row cascades to its records.
		if err := db.Catalog.MappingDataset.DeleteOneID(FribbDatasetID).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if ids, _ := AnimeIDs(ctx, db.Catalog, 900001); len(ids) != 1 || ids[0].DatasetID != XMLDatasetID {
			t.Fatalf("after delete = %v", ids)
		}
	})
}

func TestDue(t *testing.T) {
	now := time.Now()
	recent, old := now.Add(-time.Hour), now.Add(-7*time.Hour)
	for _, tc := range []struct {
		row  ent.MappingDataset
		want bool
	}{
		{ent.MappingDataset{Enabled: true, RepoURL: sceneRepo, RefreshIntervalMin: 360}, true},
		{ent.MappingDataset{Enabled: true, RepoURL: sceneRepo, RefreshIntervalMin: 360, CheckedAt: &recent}, false},
		{ent.MappingDataset{Enabled: true, RepoURL: sceneRepo, RefreshIntervalMin: 360, CheckedAt: &old}, true},
		{ent.MappingDataset{Enabled: false, RepoURL: sceneRepo, RefreshIntervalMin: 360}, false},
		{ent.MappingDataset{Enabled: true, RefreshIntervalMin: 360}, false},
	} {
		if got := Due(&tc.row, now); got != tc.want {
			t.Errorf("Due(%+v) = %v", tc.row, got)
		}
	}
	if ContributionURL(&ent.MappingDataset{RepoURL: sceneRepo, Ref: "main", Path: "scene-mappings.json", Format: mappingdataset.FormatSceneMappings}) !=
		sceneRepo+"/edit/main/scene-mappings.json" {
		t.Fatal("contribution URL")
	}
	if ContributionURL(&ent.MappingDataset{Ref: "main", Path: "x.json"}) != "" {
		t.Fatal("contribution URL without repository")
	}
}

func equalMaps(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
