package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
)

func syntheticDefinitionArchive(t *testing.T, sha string, files map[string]string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	top := "Indexers-" + sha + "/definitions/v11/"
	for name, data := range files {
		if err := tw.WriteHeader(&tar.Header{Name: top + name, Typeflag: tar.TypeReg, Mode: 0o644, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(data))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func TestDefinitionFeedPinAndUpdate(t *testing.T) {
	app := openIndexerTestApp(t)
	ctx := t.Context()
	sha := strings.Repeat("c", 40)
	archive := syntheticDefinitionArchive(t, sha, map[string]string{
		"grebe.yml": "id: grebe\nname: Grebe\nlinks: [https://grebe.invalid/]\ncaps: {}\nsearch:\n  paths: [{path: \"{{ .Keywords }}\"}]\n",
	})
	files, err := feed.Extract(bytes.NewReader(archive), "definitions/v11")
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/Prowlarr/Indexers/tar.gz/"+sha {
			http.NotFound(w, r)
			return
		}
		w.Write(archive)
	}))
	defer srv.Close()
	t.Cleanup(managed.SetDefinitionArchiveOriginForTest(srv.URL))

	// Feeds list by precedence and id: autobrr (with its embedded baseline
	// active, ACQ-043) before the Prowlarr feed. prowlarrFirst puts the
	// Prowlarr feed at index 0 for the checks below.
	// prowlarrFirst orders the default feeds Prowlarr, autobrr, Jackett.
	prowlarrFirst := func(feeds []gen.DefinitionFeed) []gen.DefinitionFeed {
		rank := map[string]int{definitions.ProwlarrFeed: 0, definitions.AutobrrFeed: 1, definitions.JackettFeed: 2}
		slices.SortStableFunc(feeds, func(a, b gen.DefinitionFeed) int { return rank[a.Id] - rank[b.Id] })
		return feeds
	}
	feeds, err := app.ListDefinitionFeeds(ctx)
	feeds = prowlarrFirst(feeds)
	if err != nil || len(feeds) != 3 || feeds[0].Id != definitions.ProwlarrFeed || !feeds[0].Follow || feeds[2].Id != definitions.JackettFeed || feeds[2].Enabled || feeds[0].PinnedCommit != definitions.DefaultPin.Commit ||
		feeds[0].ActiveCommit != nil {
		t.Fatalf("default feeds = %+v, %v", feeds, err)
	}
	if irc := feeds[1]; irc.Id != definitions.AutobrrFeed || irc.ActiveCommit == nil ||
		*irc.ActiveCommit != definitions.BaselinePrefix+definitions.AutobrrPin.Commit || irc.ValidDefinitions == 0 {
		t.Fatalf("autobrr feed = %+v", irc)
	}
	pin := gen.DefinitionFeedPin{Commit: sha, Tree: feed.TreeID(files)}
	var problem *httpapi.Problem
	if _, err := app.UpdateDefinitionFeedPin(ctx, definitions.ProwlarrFeed, "stale", pin); !errors.As(err, &problem) || problem.Status != 412 {
		t.Fatalf("stale pin = %v", err)
	}
	tag := httpapi.NamingETag(feeds[0].Version)
	if _, err := app.UpdateDefinitionFeedPin(ctx, definitions.ProwlarrFeed, tag, gen.DefinitionFeedPin{Commit: "master", Tree: pin.Tree}); !errors.As(err, &problem) || problem.Status != 422 {
		t.Fatalf("invalid pin = %v", err)
	}
	if _, err := app.UpdateDefinitionFeedPin(ctx, "missing", tag, pin); !errors.As(err, &problem) || problem.Status != 404 {
		t.Fatalf("missing feed pin = %v", err)
	}
	saved, err := app.UpdateDefinitionFeedPin(ctx, definitions.ProwlarrFeed, tag, pin)
	if err != nil || saved.PinnedCommit != sha || saved.Follow || saved.Version != feeds[0].Version+1 {
		t.Fatalf("pin = %+v, %v", saved, err)
	}
	var queued int
	if err := app.store.State.DB.QueryRowContext(ctx, "SELECT count(*) FROM river_job WHERE kind = 'definitions_update'").Scan(&queued); err != nil || queued != 1 {
		t.Fatalf("queued jobs = %d, %v", queued, err)
	}
	if _, err := app.RefreshDefinitionFeed(ctx, definitions.ProwlarrFeed); err != nil {
		t.Fatal(err)
	}
	worker := app.managed.DefinitionUpdateWorker()
	if err := worker.Work(ctx, &river.Job[managed.DefinitionsUpdateArgs]{Args: managed.DefinitionsUpdateArgs{Feed: definitions.ProwlarrFeed}}); err != nil {
		t.Fatal(err)
	}
	feeds, err = app.ListDefinitionFeeds(ctx)
	feeds = prowlarrFirst(feeds)
	if err != nil || feeds[0].ActiveCommit == nil || *feeds[0].ActiveCommit != sha || feeds[0].Definitions != 1 ||
		feeds[0].ValidDefinitions != 1 || feeds[0].LastChecked == nil || feeds[0].LastError != "" {
		t.Fatalf("feeds after update = %+v, %v", feeds, err)
	}
	resolved, err := definitions.Resolve(ctx, app.store.Catalog, "grebe")
	if err != nil || resolved.Meta.Name != "Grebe" {
		t.Fatalf("resolve = %+v, %v", resolved, err)
	}
	// A job for a removed feed completes without retrying.
	if err := worker.Work(ctx, &river.Job[managed.DefinitionsUpdateArgs]{Args: managed.DefinitionsUpdateArgs{Feed: "missing"}}); err != nil {
		t.Fatalf("missing feed job = %v", err)
	}
}
