package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	stdmaps "maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
)

// The archive fixture replays the recorded Internet Archive JSON schema. Only
// release-specific values are replaced. The test definition uses the same JSON
// selectors and .torrent route and sends all HTTP requests to the local fake.
const e111Definition = `id: internetarchive
name: Internet Archive
type: public
links: [https://internetarchive.invalid/]
caps:
  categorymappings:
    - {id: movies, cat: TV, desc: movies}
  modes:
    search: [q]
    tv-search: [q, season, ep]
search:
  paths:
    - path: advancedsearch.php
      response:
        type: json
  inputs:
    q: 'format:("Archive BitTorrent"){{ if .Keywords }} AND {{ .Keywords }}{{ end }}'
    output: json
  rows:
    selector: response.docs
    count:
      selector: response.numFound
  fields:
    _id:
      selector: identifier
    category:
      selector: mediatype
    title:
      selector: title
    details:
      text: "details/{{ .Result._id }}"
    download:
      text: "download/{{ .Result._id }}/{{ .Result._id }}_archive.torrent"
    date:
      selector: publicdate
    size:
      selector: item_size
    grabs:
      selector: downloads
    seeders:
      text: 1
`

type e111Tracker struct {
	record       map[string]json.RawMessage
	commit, tree string
}

func newE111Tracker(t *testing.T) e111Tracker {
	t.Helper()
	path := "../domain/acquisition/cardigann/testdata/prowlarr/recorded/internetarchive.yml.json"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Cases []struct {
			Body struct {
				Response struct {
					Docs []map[string]json.RawMessage
				}
			}
		}
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) == 0 || len(fixture.Cases[0].Body.Response.Docs) == 0 {
		t.Fatal("recorded Internet Archive fixture has no results")
	}
	sha := strings.Repeat("e", 40)
	archive := syntheticDefinitionArchive(t, sha, map[string]string{"internetarchive.yml": e111Definition})
	files, err := feed.Extract(bytes.NewReader(archive), "definitions/v11")
	if err != nil {
		t.Fatal(err)
	}
	url := e111Server(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/"+sha) {
			_, _ = w.Write(archive)
			return
		}
		http.NotFound(w, r)
	})
	t.Cleanup(managed.SetDefinitionArchiveOriginForTest(url))
	return e111Tracker{fixture.Cases[0].Body.Response.Docs[0], sha, feed.TreeID(files)}
}

func (tracker e111Tracker) install(run *e111Run) {
	run.Helper()
	list := run.call("list definition feeds", "GET", "/api/v1/settings/indexer-definitions", "", 200)
	feeds := decode[[]gen.DefinitionFeed](run.T, list)
	i := slices.IndexFunc(feeds, func(feed gen.DefinitionFeed) bool { return feed.Id == definitions.ProwlarrFeed })
	if i == -1 {
		run.Fatal("definition feed / missing Prowlarr")
	}
	body := fmt.Sprintf(`{"commit":%q,"tree":%q}`, tracker.commit, tracker.tree)
	w := run.sendIfMatch("PUT", "/api/v1/settings/indexer-definitions/"+definitions.ProwlarrFeed+"/pin",
		httpapi.NamingETag(feeds[i].Version), body, run.owner)
	if w.Code != http.StatusAccepted {
		run.Fatalf("pin local public definition feed: HTTP %d: %s", w.Code, w.Body)
	}
	run.start()
	run.wait("activate local public definition", func() bool {
		list := run.call("read definition feed status", "GET", "/api/v1/settings/indexer-definitions", "", 200)
		return slices.ContainsFunc(decode[[]gen.DefinitionFeed](run.T, list), func(feed gen.DefinitionFeed) bool {
			return feed.Id == definitions.ProwlarrFeed && valueOf(feed.ActiveCommit) == tracker.commit
		})
	})
}

type e111Indexer struct {
	t       *testing.T
	record  map[string]json.RawMessage
	torrent bool
	pack    bool

	mu     sync.Mutex
	offers []e111Offer // newest first, including previous results for the RSS cursor
}

func (indexer *e111Indexer) publish(offers []e111Offer) {
	indexer.mu.Lock()
	defer indexer.mu.Unlock()
	indexer.offers = append(slices.Clone(offers), indexer.offers...)
}

func (indexer *e111Indexer) serve(w http.ResponseWriter, r *http.Request) {
	indexer.mu.Lock()
	defer indexer.mu.Unlock()
	if indexer.torrent {
		indexer.serveTracker(w, r)
		return
	}
	switch r.URL.Query().Get("t") {
	case "caps", "get":
		(&tvFlowServices{t: indexer.t}).serveIndexer(w, r)
	case "search", "tvsearch":
		fmt.Fprint(w, `<rss><channel>`)
		for _, offer := range indexer.offers {
			fmt.Fprintf(w, `<item><guid>%s</guid><title>%s</title><enclosure url="/api?t=get&amp;id=%s" length="1500000000"/><attr name="category" value="5000"/></item>`,
				offer.id, offer.title, offer.id)
		}
		fmt.Fprint(w, `</channel></rss>`)
	default:
		http.NotFound(w, r)
	}
}

func (indexer *e111Indexer) serveTracker(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/advancedsearch.php" {
		rows := make([]map[string]json.RawMessage, 0, len(indexer.offers))
		for i, offer := range indexer.offers {
			doc := stdmaps.Clone(indexer.record)
			doc["identifier"] = json.RawMessage(fmt.Sprintf("%q", offer.id))
			doc["title"] = json.RawMessage(fmt.Sprintf("%q", offer.title))
			doc["publicdate"] = json.RawMessage(fmt.Sprintf("%q", time.Now().Add(time.Duration(-i)*time.Second).UTC().Format(time.RFC3339)))
			doc["item_size"] = json.RawMessage("1500000000")
			if indexer.pack {
				doc["item_size"] = json.RawMessage("4500000000")
			}
			delete(doc, "btih")
			rows = append(rows, doc)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"response": map[string]any{"docs": rows, "numFound": len(rows)}})
		return
	}
	for _, offer := range indexer.offers {
		if r.URL.Path == "/download/"+offer.id+"/"+offer.id+"_archive.torrent" {
			name := offer.title + ".mkv"
			w.Header().Set("Content-Type", "application/x-bittorrent")
			if indexer.pack {
				fmt.Fprint(w, "d4:infod5:filesl")
				for episode := 1; episode <= 3; episode++ {
					name := strings.Replace(offer.title, ".S01.", fmt.Sprintf(".S01E%02d.", episode), 1) + ".mkv"
					fmt.Fprintf(w, "d6:lengthi%de4:pathl%d:%see", len(e111Payload(offer.id)), len(name), name)
				}
				fmt.Fprintf(w, "e4:name%d:%s12:piece lengthi2097152e6:pieces20:012345678901234567897:privatei0eee", len(offer.title), offer.title)
				return
			}
			fmt.Fprintf(w, "d4:infod6:lengthi%de4:name%d:%s12:piece lengthi1048576e6:pieces20:012345678901234567897:privatei0eee", len(e111Payload(offer.id)), len(name), name)
			return
		}
	}
	http.NotFound(w, r)
}

// e111NZBFast adds a controllable downloading interval to the TV workflow
// fake. NZBFast's queue marker and history survive every Bonnyread restart.
type e111NZBFast struct {
	t        *testing.T
	root     string
	mu       sync.Mutex
	marker   string
	finished bool
	adds     int
}

func (fake *e111NZBFast) count() int {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	return fake.adds
}

func (fake *e111NZBFast) complete(marker string) {
	fake.t.Helper()
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if fake.marker != marker {
		fake.t.Fatalf("complete NZBFast / marker %s, want %s", fake.marker, marker)
	}
	fake.finished = true
}

func (fake *e111NZBFast) serve(w http.ResponseWriter, r *http.Request) {
	fake.mu.Lock()
	defer fake.mu.Unlock()
	q := r.URL.Query()
	if q.Get("name") == "delete" {
		fmt.Fprint(w, `{"status":true}`)
		return
	}
	switch q.Get("mode") {
	case "addfile":
		file, _, err := r.FormFile("nzbfile")
		if err != nil {
			fake.t.Errorf("NZBFast add / missing NZB: %v", err)
			http.Error(w, "no NZB", http.StatusBadRequest)
			return
		}
		defer r.MultipartForm.RemoveAll()
		body, err := io.ReadAll(file)
		_ = file.Close()
		if err != nil || string(body) != tvFlowNZB || q.Get("cat") != nzbfast.TVCategory || q.Get("nzbname") == "" {
			fake.t.Errorf("NZBFast add / wrong payload, category or marker: %v", err)
		}
		fake.marker, fake.finished = q.Get("nzbname"), false
		fake.adds++
		fmt.Fprint(w, `{"status":true,"nzo_ids":["NZB-tv"],"held":[]}`)
	case "queue":
		if fake.marker != "" && !fake.finished {
			fmt.Fprintf(w, `{"queue":{"slots":[{"nzo_id":"NZB-tv","filename":%q,"status":"Downloading"}],"noofslots":1,"noofslots_total":1}}`, fake.marker)
			return
		}
		(&tvFlowServices{}).serveNZBFast(w, r)
	case "history":
		if fake.finished {
			fmt.Fprint(w, tvNZBFastHistory(fake.marker, filepath.Join(fake.root, nzbfast.TVCategory, fake.marker)))
			return
		}
		(&tvFlowServices{}).serveNZBFast(w, r)
	case "status":
		fmt.Fprint(w, `{"status":{"diskspace1":100}}`)
	default:
		(&tvFlowServices{t: fake.t, downloads: fake.root}).serveNZBFast(w, r)
	}
}
