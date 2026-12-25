package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// syntheticFeedArchive builds a GitHub-style commit tarball holding
// definitions/v11 with the given files. Bodies are project-authored.
func syntheticFeedArchive(t *testing.T, commit string, files map[string]string) ([]byte, string) {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	write := func(h *tar.Header, body string) {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	write(&tar.Header{Typeflag: tar.TypeXGlobalHeader, Name: "pax_global_header", PAXRecords: map[string]string{"comment": commit}}, "")
	root := "Indexers-" + commit + "/definitions/v11/"
	write(&tar.Header{Typeflag: tar.TypeDir, Name: root, Mode: 0o755}, "")
	var list []feed.File
	for name, body := range files {
		write(&tar.Header{Typeflag: tar.TypeReg, Name: root + name, Mode: 0o644, Size: int64(len(body))}, body)
		list = append(list, feed.File{Name: name, Data: []byte(body)})
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	extracted, err := feed.Extract(bytes.NewReader(buf.Bytes()), commit, feed.DefaultPath)
	if err != nil {
		t.Fatal(err)
	}
	return buf.Bytes(), feed.TreeID(extracted)
}

func TestIndexerDefinitionFeedUpdate(t *testing.T) {
	app := openIndexerTestApp(t)
	ctx := t.Context()
	commitA, commitB := strings.Repeat("a", 40), strings.Repeat("b", 40)
	archiveA, treeA := syntheticFeedArchive(t, commitA, map[string]string{
		"alpha.yml": "id: alpha\nname: Alpha\n", "broken.yml": "id: [\n", "schema.json": "{}",
	})
	archiveB, treeB := syntheticFeedArchive(t, commitB, map[string]string{"alpha.yml": "id: alpha\nname: Alpha 2\n"})
	var mu sync.Mutex
	var requests []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests = append(requests, r.URL.Path)
		mu.Unlock()
		switch r.URL.Path {
		case "/Prowlarr/Indexers/tar.gz/" + commitA:
			_, _ = w.Write(archiveA)
		case "/Prowlarr/Indexers/tar.gz/" + commitB:
			_, _ = w.Write(archiveB)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	app.definitionArchiveBase = server.URL

	handler, err := httpapi.New(app, "http://127.0.0.1:7979")
	if err != nil {
		t.Fatal(err)
	}
	login, err := app.Login(ctx, "test-owner", "synthetic indexer test password")
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, path, body string, headers map[string]string, status int) gen.IndexerDefinitionFeed {
		t.Helper()
		req := httptest.NewRequest(method, "http://127.0.0.1:7979"+path, strings.NewReader(body))
		req.Header.Set("Origin", "http://127.0.0.1:7979")
		req.AddCookie(&http.Cookie{Name: "bonnyread_session", Value: login.Token})
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		if rec.Code != status {
			t.Fatalf("%s %s: status %d (wanted %d), response %s", method, path, rec.Code, status, rec.Body)
		}
		var out gen.IndexerDefinitionFeed
		if status < 300 {
			if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}

	initial := call("GET", "/api/v1/settings/indexer-definitions", "", nil, 200)
	if initial.Pin.Commit != feed.DefaultCommit || initial.Pin.Tree != feed.DefaultTree || len(initial.Sets) != 0 || initial.Name != feed.DefaultName {
		t.Fatalf("initial feed = %+v", initial)
	}
	pin := func(version int, commit, tree string, status int) gen.IndexerDefinitionFeed {
		return call("PUT", "/api/v1/settings/indexer-definitions/pin", fmt.Sprintf(`{"commit":%q,"tree":%q}`, commit, tree),
			map[string]string{"If-Match": fmt.Sprintf("%q", fmt.Sprint(version))}, status)
	}
	pin(initial.Version+1, commitA, treeA, 412)
	call("PUT", "/api/v1/settings/indexer-definitions/pin", `{"commit":"main","tree":"x"}`,
		map[string]string{"If-Match": fmt.Sprintf("%q", fmt.Sprint(initial.Version))}, 400)

	// A wrong tree ID is rejected after download and nothing is staged.
	pinned := pin(initial.Version, commitA, strings.Repeat("0", 40), 202)
	if err := app.updateDefinitionFeed(ctx); err != nil {
		t.Fatal(err)
	}
	if got := call("GET", "/api/v1/settings/indexer-definitions", "", nil, 200); got.LastError != "tree_mismatch" || len(got.Sets) != 0 {
		t.Fatalf("tree mismatch = %+v", got)
	}

	pinned = pin(pinned.Version, commitA, treeA, 202)
	if err := app.updateDefinitionFeed(ctx); err != nil {
		t.Fatal(err)
	}
	got := call("GET", "/api/v1/settings/indexer-definitions", "", nil, 200)
	if got.LastError != "" || len(got.Sets) != 1 || got.Sets[0].Status != "active" || got.Sets[0].Report.Valid != 1 ||
		got.Sets[0].Report.Invalid != 1 || got.Sets[0].Report.Failures[0].Id != "broken" || got.Sets[0].Report.Failures[0].Issues[0].Code != feed.CodeYAML {
		t.Fatalf("feed after A = %+v", got)
	}
	alpha, err := app.store.ActiveDefinition(ctx, feed.DefaultName, "alpha")
	if err != nil || alpha.Meta.Name != "Alpha" {
		t.Fatalf("alpha = %+v, %v", alpha, err)
	}
	// An update at the active pin does not download again.
	before := len(requests)
	if err := app.updateDefinitionFeed(ctx); err != nil {
		t.Fatal(err)
	}
	if len(requests) != before {
		t.Fatal("unchanged pin downloaded the archive again")
	}

	pin(pinned.Version, commitB, treeB, 202)
	if err := app.updateDefinitionFeed(ctx); err != nil {
		t.Fatal(err)
	}
	if alpha, _ := app.store.ActiveDefinition(ctx, feed.DefaultName, "alpha"); alpha.Meta.Name != "Alpha 2" {
		t.Fatalf("alpha after B = %+v", alpha)
	}
	// Revert to the retained set for A.
	reverted := call("POST", "/api/v1/settings/indexer-definitions/sets/"+commitA+"/activate", "", nil, 200)
	var active string
	for _, s := range reverted.Sets {
		if s.Status == "active" {
			active = s.Commit
		}
	}
	if active != commitA || len(reverted.Sets) != 2 {
		t.Fatalf("revert = %+v", reverted)
	}
	if alpha, _ := app.store.ActiveDefinition(ctx, feed.DefaultName, "alpha"); alpha.Meta.Name != "Alpha" {
		t.Fatalf("alpha after revert = %+v", alpha)
	}
	call("POST", "/api/v1/settings/indexer-definitions/sets/"+strings.Repeat("c", 40)+"/activate", "", nil, 404)
}
