package irc

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/definitionfeed"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestDefinitionFeedSQLite(t *testing.T) {
	s, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	feedConformance(t, s)
}

func TestDefinitionFeedPostgres(t *testing.T) {
	s, err := store.OpenConfigured(t.Context(), t.TempDir(), store.PostgreSQL(storetest.PostgresDSN(t)), store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	feedConformance(t, s)
}

const fakeDefinition = `---
version: 2
name: Fake Tracker
identifier: faketracker
urls: [https://fake.invalid/]
protocol: torrent
settings:
  - {name: passkey, type: secret}
irc:
  network: Fake
  server: irc.fake.invalid
  port: 6697
  tls: true
  channels:
    - name: "#fake"
      announcers: [Bot]
      parse:
        type: single
        lines:
          - pattern: 'New: (?P<releaseName>.+) id=(?P<torrentId>\d+)'
            tests:
              - line: 'New: Some.Release id=5'
                expect: {releaseName: Some.Release, torrentId: "5"}
        match:
          downloadurl: "/dl/{{ .torrentId }}?passkey={{ .passkey }}"
`

// autobrrTarball builds a commit tarball in autobrr's layout.
func autobrrTarball(t *testing.T, sha string, files map[string]string) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	top := "autobrr-" + sha + "/"
	for _, dir := range []string{top, top + "internal/", top + "internal/indexer/", top + "internal/indexer/definitions/",
		top + "internal/indexer/definitions/deprecated/"} {
		if err := tw.WriteHeader(&tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0o775}); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: top + "internal/indexer/definitions/" + name, Typeflag: tar.TypeReg,
			Mode: 0o644, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(data))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

// FeedKind is how the app registers the autobrr feed's validator.
var testKind = definitions.Kind{IsDefinition: IsDefinition, Validate: Validate, Nested: true}

func feedConformance(t *testing.T, s *store.Store) {
	ctx := t.Context()
	if err := definitions.EnsureDefaultFeeds(ctx, s.Catalog); err != nil {
		t.Fatal(err)
	}
	row, err := s.Catalog.DefinitionFeed.Get(ctx, definitions.AutobrrFeed)
	if err != nil || row.Kind != definitionfeed.KindIrc || row.PinnedCommit != BaselineCommit {
		t.Fatalf("autobrr feed %+v %v", row, err)
	}

	// First boot: the embedded baseline becomes the active set (ACQ-043).
	var files []feed.File
	for _, f := range Baseline() {
		files = append(files, feed.File{Name: f.Name, Data: f.Data})
	}
	imported, err := definitions.ImportBaseline(ctx, s, definitions.AutobrrFeed, BaselineCommit, files, testKind)
	if err != nil || !imported {
		t.Fatalf("import baseline: %v %v", imported, err)
	}
	if again, err := definitions.ImportBaseline(ctx, s, definitions.AutobrrFeed, BaselineCommit, files, testKind); err != nil || again {
		t.Fatalf("second import: %v %v", again, err)
	}
	resolved, err := definitions.ResolveKind(ctx, s.Catalog, definitionfeed.KindIrc, "ipt")
	if err != nil || !strings.HasPrefix(resolved.Commit, definitions.BaselinePrefix) || resolved.Meta.Name != "IPTorrents" {
		t.Fatalf("resolve baseline ipt: %+v %v", resolved, err)
	}
	if _, err := definitions.Resolve(ctx, s.Catalog, "ipt"); err == nil {
		t.Fatal("an IRC definition resolved as Cardigann")
	}

	// A fetched set supersedes the baseline. Its tombstone shares an id
	// with nothing live here; a duplicate id keeps the live body.
	sha := strings.Repeat("ab", 20)
	upstream := map[string]string{
		"faketracker.yaml":            fakeDefinition,
		"generic_rss.yaml":            "identifier: rss\nname: Generic RSS\n",
		"deprecated/oldtracker.yaml":  "identifier: oldtracker\nname: Old\nreason: Tracker shut down\nalias_of: faketracker\n",
		"deprecated/faketracker.yaml": "identifier: faketracker\nname: Fake\nreason: duplicate\n",
	}
	tarball := autobrrTarball(t, sha, upstream)
	extracted, err := feed.ExtractNested(bytes.NewReader(tarball), "internal/indexer/definitions")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/autobrr/autobrr/tar.gz/"+sha {
			http.NotFound(w, r)
			return
		}
		w.Write(tarball)
	}))
	defer srv.Close()
	if _, err := definitions.SetPin(ctx, s.Catalog, definitions.AutobrrFeed, row.Version+1,
		definitions.Pin{Commit: sha, Tree: feed.TreeID(extracted)}); err != nil {
		t.Fatal(err)
	}
	updater := &definitions.Updater{Store: s, Origin: srv.URL, Kinds: map[string]definitions.Kind{"irc": testKind},
		Client: func(context.Context) (*httpx.Client, error) {
			return httpx.New(httpx.Policy{Purpose: "definitions", Host: "test", Class: httpx.AdminConfigured, Timeout: 10 * time.Second})
		}}
	out, err := updater.Update(ctx, definitions.AutobrrFeed)
	if err != nil || !out.Changed || out.Report.Definitions != 3 || out.Report.Valid != 2 {
		t.Fatalf("update: %+v %v", out, err)
	}
	resolved, err = definitions.ResolveKind(ctx, s.Catalog, definitionfeed.KindIrc, "faketracker")
	if err != nil || resolved.Commit != sha || resolved.Meta.Tombstone != nil {
		t.Fatalf("resolve fetched: %+v %v", resolved, err)
	}
	tomb, err := definitions.ResolveKind(ctx, s.Catalog, definitionfeed.KindIrc, "oldtracker")
	if err != nil || tomb.Meta.Tombstone == nil || tomb.Meta.Tombstone.AliasOf != "faketracker" {
		t.Fatalf("tombstone: %+v %v", tomb, err)
	}
	// Ids missing from the fetched set fall back to the retained baseline
	// body (ACQ-048 keeps indexers on the last valid body).
	if fallback, err := definitions.ResolveKind(ctx, s.Catalog, definitionfeed.KindIrc, "ptp"); err != nil || !fallback.Fallback {
		t.Fatalf("fallback: %+v %v", fallback, err)
	}
}
