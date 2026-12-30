package app

// A Cardigann indexer against a synthetic site: the definition and pages are
// project-authored, never taken from a real tracker (ACQ-036/038).

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const sandpiperDefinition = `id: sandpiper
name: Sandpiper
type: private
links:
  - https://sandpiper.invalid/
settings:
  - {name: username, type: text, label: User}
  - {name: password, type: password, label: Pass}
caps:
  categorymappings:
    - {id: 7, cat: Movies/HD, desc: "HD"}
    - {id: 8, cat: TV/HD, desc: "Series"}
  modes:
    search: [q]
    movie-search: [q]
login:
  method: post
  path: login.php
  inputs:
    user: '{{ .Config.username }}'
    pass: '{{ .Config.password }}'
  error:
    - selector: div.bad
  test:
    path: home
    selector: a[href="/logout"]
search:
  paths:
    - path: browse
  inputs:
    q: '{{ .Keywords }}'
  rows:
    selector: 'table.list tr.row'
  fields:
    category:
      selector: td.cat
      attribute: data-cat
    title:
      selector: a.name
    details:
      selector: a.name
      attribute: href
    download:
      selector: a.get
      attribute: href
    size:
      selector: td.size
    date:
      selector: td.date
    seeders:
      selector: td.seeds
`

const sandpiperPassword = "sandpiper synthetic secret"

// storeTestDefinitions pins the default feed to a synthetic archive and runs
// the update job, so Resolve finds the given definitions.
func storeTestDefinitions(t *testing.T, app *App, files map[string]string) {
	t.Helper()
	storeTestDefinitionsAt(t, app, "d", files)
}

// storeTestDefinitionsAt does the same for the synthetic commit mark*40.
func storeTestDefinitionsAt(t *testing.T, app *App, mark string, files map[string]string) {
	t.Helper()
	ctx := t.Context()
	sha := strings.Repeat(mark, 40)
	archive := syntheticDefinitionArchive(t, sha, files)
	extracted, err := feed.Extract(bytes.NewReader(archive), "definitions/v11")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write(archive) }))
	t.Cleanup(srv.Close)
	t.Cleanup(managed.SetDefinitionArchiveOriginForTest(srv.URL))
	prowlarr, err := app.store.Catalog.DefinitionFeed.Get(ctx, definitions.ProwlarrFeed)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := app.UpdateDefinitionFeedPin(ctx, definitions.ProwlarrFeed, httpapi.NamingETag(prowlarr.Version),
		gen.DefinitionFeedPin{Commit: sha, Tree: feed.TreeID(extracted)}); err != nil {
		t.Fatal(err)
	}
	worker := app.managed.DefinitionUpdateWorker()
	if err := worker.Work(ctx, &river.Job[managed.DefinitionsUpdateArgs]{Args: managed.DefinitionsUpdateArgs{Feed: definitions.ProwlarrFeed}}); err != nil {
		t.Fatal(err)
	}
}

func TestCardigannIndexerSearchRSSAndGrab(t *testing.T) {
	app := openIndexerTestApp(t)
	ctx := t.Context()
	var logins, searches, grabs atomic.Int32
	torrent := []byte("d4:infod4:name8:sandpipe6:lengthi1eee")
	site := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authenticated := false
		if c, err := r.Cookie("sess"); err == nil && c.Value == "good" {
			authenticated = true
		}
		switch {
		case r.URL.Path == "/login.php" && r.Method == http.MethodPost:
			logins.Add(1)
			if r.PostFormValue("user") == "ana" && r.PostFormValue("pass") == sandpiperPassword {
				http.SetCookie(w, &http.Cookie{Name: "sess", Value: "good", Path: "/"})
				http.Redirect(w, r, "/home", http.StatusFound)
				return
			}
			w.Write([]byte(`<div class="bad">Wrong password</div>`))
		case !authenticated:
			http.Redirect(w, r, "/login.php", http.StatusFound)
		case r.URL.Path == "/home":
			w.Write([]byte(`<a href="/logout">Logout</a>`))
		case r.URL.Path == "/browse":
			searches.Add(1)
			if strings.Contains(r.URL.Query().Get("q"), sandpiperPassword) {
				t.Error("search query carried the password")
			}
			now := time.Now().Unix()
			fmt.Fprintf(w, `<html><body><a href="/logout">Logout</a><table class="list">
<tr class="row"><td class="cat" data-cat="7"></td><td><a class="name" href="details.php?id=1">Lantern.Harbor.2024.1080p.WEB-DL.H264-Sandpiper</a></td>
<td><a class="get" href="dl/1.torrent">dl</a></td><td class="size">1.5 GB</td><td class="date">%d</td><td class="seeds">12</td></tr>
<tr class="row"><td class="cat" data-cat="8"></td><td><a class="name" href="details.php?id=2">Other.Show.S01E01.1080p.WEB-DL-Sandpiper</a></td>
<td><a class="get" href="dl/2.torrent">dl</a></td><td class="size">1 GB</td><td class="date">%d</td><td class="seeds">3</td></tr>
</table></body></html>`, now-60, now-120)
		case r.URL.Path == "/dl/1.torrent":
			grabs.Add(1)
			w.Header().Set("Content-Type", "application/x-bittorrent")
			w.Write(torrent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer site.Close()

	create := func(input gen.IndexerCreate) (gen.Indexer, error) {
		input.Driver = "cardigann"
		if input.BaseUrl == "" {
			input.BaseUrl = site.URL + "/"
		}
		row, _, err := app.CreateIndexer(ctx, input)
		return row, err
	}
	definitionID := "sandpiper"
	settings := map[string]string{"username": "ana", "password": sandpiperPassword}
	var problem *httpapi.Problem
	// Saving needs a stored, valid definition.
	if _, err := create(gen.IndexerCreate{Name: "Sandpiper", DefinitionId: &definitionID, Settings: &settings}); !errors.As(err, &problem) || problem.Status != 400 {
		t.Fatalf("create before the definition was stored = %v", err)
	}
	storeTestDefinitions(t, app, map[string]string{"sandpiper.yml": sandpiperDefinition})
	if _, err := create(gen.IndexerCreate{Name: "Sandpiper"}); !errors.As(err, &problem) || problem.Status != 400 {
		t.Fatalf("create without a definition id = %v", err)
	}
	unknown := map[string]string{"cookie": "x"}
	if _, err := create(gen.IndexerCreate{Name: "Sandpiper", DefinitionId: &definitionID, Settings: &unknown}); !errors.As(err, &problem) || problem.Status != 400 {
		t.Fatalf("create with an unknown setting = %v", err)
	}
	if _, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: "Torznab", Driver: "torznab", BaseUrl: site.URL,
		DefinitionId: &definitionID}); !errors.As(err, &problem) || problem.Status != 400 {
		t.Fatalf("torznab with a definition id = %v", err)
	}
	created, err := create(gen.IndexerCreate{Name: "Sandpiper", DefinitionId: &definitionID, Settings: &settings})
	if err != nil {
		t.Fatal(err)
	}
	if created.Protocol != "torrent" || created.DefinitionId == nil || *created.DefinitionId != definitionID ||
		created.SettingsSet == nil || strings.Join(*created.SettingsSet, ",") != "password,username" {
		t.Fatalf("created = %+v", created)
	}
	tested, _, err := app.TestIndexer(ctx, created.Id.String())
	if err != nil || tested.Capabilities == nil || len(tested.Capabilities.Modes["movie"]) == 0 {
		t.Fatalf("test connection = %+v, %v", tested.Capabilities, err)
	}

	row, err := managed.ReadIndexer(ctx, app.store.Catalog, created.Id.String())
	if err != nil {
		t.Fatal(err)
	}
	caps, err := app.managed.IndexerCaps(ctx, row, "interactive", false)
	if err != nil {
		t.Fatal(err)
	}
	client, err := app.managed.OutboundIndexer(ctx, row, "interactive")
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	categories := acquisition.ExpandCategories(row.MovieCategories, caps)
	queries := acquisition.MovieQueries(acquisition.Movie{Title: "Lantern Harbor", Year: 2024}, caps, row.SearchParameters, categories)
	if len(queries) == 0 {
		t.Fatalf("no movie queries for caps %+v", caps)
	}
	releases, _, err := app.managed.IndexerPages(ctx, row, client, "interactive", caps, queries[0], categories, nil)
	if err != nil || len(releases) != 1 || releases[0].Protocol != model.ProtocolTorrent ||
		!strings.HasPrefix(releases[0].Title, "Lantern.Harbor.2024") || releases[0].Download == "" {
		t.Fatalf("search releases = %+v, %v", releases, err)
	}
	if logins.Load() != 1 {
		t.Fatalf("logins = %d", logins.Load())
	}

	// RSS reuses the stored session and reads movie and TV categories.
	rss, _, err := app.managed.PollIndexerRSS(ctx, row)
	if err != nil || len(rss) != 2 || rss[0].Key != releases[0].Key || !strings.HasPrefix(rss[1].Title, "Other.Show.S01E01") {
		t.Fatalf("rss = %+v, %v", rss, err)
	}
	if logins.Load() != 1 || searches.Load() != 2 {
		t.Fatalf("after rss: logins=%d searches=%d", logins.Load(), searches.Load())
	}

	data, err := app.managed.FetchIndexerPayload(ctx, row, releases[0].Download, true)
	if err != nil || !bytes.Equal(data, torrent) || grabs.Load() != 1 {
		t.Fatalf("grab = %q, %v", data, err)
	}
	if _, err := app.managed.FetchIndexerPayload(ctx, row, releases[0].Download, false); !errors.Is(err, managed.ErrTorrentClientUnavailable) {
		t.Fatalf("usenet grab from a Cardigann indexer = %v", err)
	}

	// Wrong credentials surface as an auth failure and are recorded on the facet.
	wrong := map[string]string{"username": "ana", "password": "not the password"}
	bad, err := create(gen.IndexerCreate{Name: "Sandpiper wrong", DefinitionId: &definitionID, Settings: &wrong})
	if err != nil {
		t.Fatal(err)
	}
	badRow, err := managed.ReadIndexer(ctx, app.store.Catalog, bad.Id.String())
	if err != nil {
		t.Fatal(err)
	}
	_, _, err = app.managed.PollIndexerRSS(ctx, badRow)
	var requestErr *acquisition.RequestError
	if !errors.As(err, &requestErr) || requestErr.Class != "auth" {
		t.Fatalf("wrong password = %v", err)
	}
	if strings.Contains(err.Error(), "not the password") {
		t.Fatal("the error carried the password")
	}
}
