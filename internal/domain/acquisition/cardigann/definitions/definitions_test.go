package definitions

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/definitionset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func body(id, extra string) string {
	return "id: " + id + "\nname: " + id + "\nlinks: [https://" + id + ".invalid/]\ncaps: {}\nsearch:\n  paths: [{path: \"" + extra + "\"}]\n"
}

// commit is one synthetic revision of a feed directory.
type commit struct {
	sha   string
	files map[string]string
}

func (c commit) tarball(t *testing.T) []byte {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	top := "Indexers-" + c.sha + "/"
	for _, dir := range []string{top, top + "definitions/", top + "definitions/v11/"} {
		if err := tw.WriteHeader(&tar.Header{Name: dir, Typeflag: tar.TypeDir, Mode: 0o775}); err != nil {
			t.Fatal(err)
		}
	}
	for name, data := range c.files {
		if err := tw.WriteHeader(&tar.Header{Name: top + "definitions/v11/" + name, Typeflag: tar.TypeReg, Mode: 0o664, Size: int64(len(data))}); err != nil {
			t.Fatal(err)
		}
		tw.Write([]byte(data))
	}
	tw.Close()
	gz.Close()
	return buf.Bytes()
}

func (c commit) pin(t *testing.T) Pin {
	files, err := feed.Extract(bytes.NewReader(c.tarball(t)), "definitions/v11")
	if err != nil {
		t.Fatal(err)
	}
	return Pin{Commit: c.sha, Tree: feed.TreeID(files)}
}

type harness struct {
	t       *testing.T
	store   *store.Store
	updater *Updater
	fetches atomic.Int32
	commits map[string]commit
	clock   time.Time
}

func newHarness(t *testing.T, s *store.Store) *harness {
	h := &harness{t: t, store: s, commits: map[string]commit{}, clock: time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sha := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		c, ok := h.commits[sha]
		if !ok || !strings.HasPrefix(r.URL.Path, "/Prowlarr/Indexers/tar.gz/") {
			http.NotFound(w, r)
			return
		}
		h.fetches.Add(1)
		w.Write(c.tarball(t))
	}))
	t.Cleanup(srv.Close)
	h.updater = &Updater{Store: s, Origin: srv.URL,
		Client: func(context.Context) (*httpx.Client, error) {
			return httpx.New(httpx.Policy{Purpose: "definitions", Host: "test", Class: httpx.AdminConfigured, Timeout: 10 * time.Second})
		},
		Now: func() time.Time { h.clock = h.clock.Add(time.Minute); return h.clock },
	}
	return h
}

func (h *harness) add(sha string, files map[string]string) Pin {
	c := commit{sha: strings.Repeat(sha, 40/len(sha)), files: files}
	h.commits[c.sha] = c
	return c.pin(h.t)
}

func (h *harness) pin(p Pin) {
	ctx := h.t.Context()
	row, err := h.store.Catalog.DefinitionFeed.Get(ctx, ProwlarrFeed)
	if err != nil {
		h.t.Fatal(err)
	}
	if _, err := SetPin(ctx, h.store.Catalog, ProwlarrFeed, row.Version, p); err != nil {
		h.t.Fatal(err)
	}
}

func TestDefinitionStoreSQLite(t *testing.T) {
	s, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	conformance(t, s)
}

func TestDefinitionStorePostgres(t *testing.T) {
	s, err := store.OpenConfigured(t.Context(), t.TempDir(), store.PostgreSQL(storetest.PostgresDSN(t)), store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	conformance(t, s)
}

func conformance(t *testing.T, s *store.Store) {
	ctx := t.Context()
	catalog := s.Catalog
	if err := EnsureDefaultFeeds(ctx, catalog); err != nil {
		t.Fatal(err)
	}
	if err := EnsureDefaultFeeds(ctx, catalog); err != nil {
		t.Fatal(err)
	}
	row, err := catalog.DefinitionFeed.Get(ctx, ProwlarrFeed)
	if err != nil || row.PinnedCommit != DefaultPin.Commit || row.PinnedTree != DefaultPin.Tree || *row.SchemaVersion != 11 ||
		row.Path != "definitions/v11" || row.ActiveSetID != nil {
		t.Fatalf("default feed = %+v, %v", row, err)
	}
	if _, err := Resolve(ctx, catalog, "alpha"); !errors.Is(err, ErrDefinitionNotFound) {
		t.Fatalf("resolve before fetch = %v", err)
	}
	h := newHarness(t, s)

	a := h.add("a", map[string]string{"alpha.yml": body("alpha", "a1"), "beta.yml": body("beta", "b1"),
		"gamma.yml": body("gamma", "g1"), "schema.json": "{}"})
	h.pin(a)
	out, err := h.updater.Update(ctx, ProwlarrFeed)
	if err != nil || !out.Changed || !out.Fetched || out.Added != 3 || out.Report.Definitions != 3 || out.Report.Valid != 3 {
		t.Fatalf("first update = %+v, %v", out, err)
	}
	got, err := Resolve(ctx, catalog, "alpha")
	if err != nil || got.Commit != a.Commit || !strings.Contains(string(got.Body), "a1") || got.Fallback || got.Meta.Name != "alpha" {
		t.Fatalf("resolve alpha = %+v, %v", got, err)
	}

	// Same pin: no download, no change.
	out, err = h.updater.Update(ctx, ProwlarrFeed)
	if err != nil || out.Changed || out.Fetched || h.fetches.Load() != 1 {
		t.Fatalf("repeat update = %+v, %v (fetches %d)", out, err, h.fetches.Load())
	}

	// B changes alpha, breaks beta, removes gamma and adds delta.
	b := h.add("b", map[string]string{"alpha.yml": body("alpha", "a2"), "beta.yml": body("beta", "{{ if .Keywords }}"),
		"delta.yml": body("delta", "d1")})
	h.pin(b)
	out, err = h.updater.Update(ctx, ProwlarrFeed)
	if err != nil || !out.Changed || out.Added != 1 || out.Modified != 2 || out.Removed != 1 || out.Report.Valid != 2 ||
		len(out.Report.Issues) != 1 || out.Report.Issues[0].DefID != "beta" || out.Report.Issues[0].Errors[0] != "template" {
		t.Fatalf("update to b = %+v, %v", out, err)
	}
	if got, _ := Resolve(ctx, catalog, "alpha"); !strings.Contains(string(got.Body), "a2") || got.Commit != b.Commit {
		t.Fatalf("alpha after b = %+v", got)
	}
	// ACQ-048: the invalid beta stays on the previous valid body.
	if got, err := Resolve(ctx, catalog, "beta"); err != nil || !got.Fallback || got.Commit != a.Commit || !strings.Contains(string(got.Body), "b1") {
		t.Fatalf("beta fallback = %+v, %v", got, err)
	}
	// ACQ-051: a removed definition stays resolvable from its last body.
	if got, err := Resolve(ctx, catalog, "gamma"); err != nil || !got.Fallback {
		t.Fatalf("gamma after removal = %+v, %v", got, err)
	}
	events, err := catalog.Event.Query().Where(event.TypeEQ("acquisition.definitions_updated")).Count(ctx)
	if err != nil || events != 2 {
		t.Fatalf("events = %d, %v", events, err)
	}

	// Retention keeps three sets.
	c := h.add("c", map[string]string{"alpha.yml": body("alpha", "a3")})
	d := h.add("d", map[string]string{"alpha.yml": body("alpha", "a4")})
	for _, p := range []Pin{c, d} {
		h.pin(p)
		if _, err := h.updater.Update(ctx, ProwlarrFeed); err != nil {
			t.Fatal(err)
		}
	}
	sets, err := catalog.DefinitionSet.Query().Order(ent.Asc(definitionset.FieldID)).All(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var commits []string
	for _, set := range sets {
		commits = append(commits, set.Commit[:1]+":"+string(set.Status))
	}
	if !slices.Equal(commits, []string{"b:retired", "c:retired", "d:active"}) {
		t.Fatalf("sets = %v", commits)
	}
	if n, _ := catalog.Definition.Query().Count(ctx); n != 5 {
		t.Fatalf("definitions after pruning = %d", n)
	}

	// Pinning back to a retained commit re-activates it without a download.
	before := h.fetches.Load()
	h.pin(b)
	out, err = h.updater.Update(ctx, ProwlarrFeed)
	if err != nil || !out.Changed || out.Fetched || h.fetches.Load() != before {
		t.Fatalf("revert to b = %+v, %v", out, err)
	}
	if got, _ := Resolve(ctx, catalog, "alpha"); got.Commit != b.Commit {
		t.Fatalf("alpha after revert = %+v", got)
	}

	// A wrong tree fails closed and is recorded.
	e := h.add("e", map[string]string{"alpha.yml": body("alpha", "a5")})
	h.pin(Pin{Commit: e.Commit, Tree: d.Tree})
	if _, err := h.updater.Update(ctx, ProwlarrFeed); !errors.Is(err, feed.ErrTree) {
		t.Fatalf("wrong tree update = %v", err)
	}
	row, _ = catalog.DefinitionFeed.Get(ctx, ProwlarrFeed)
	if row.LastError == "" || row.LastChecked == nil {
		t.Fatalf("feed after failure = %+v", row)
	}
	if got, _ := Resolve(ctx, catalog, "alpha"); got.Commit != b.Commit {
		t.Fatalf("active set moved after failure: %+v", got)
	}

	// Pin validation and optimistic versioning.
	if _, err := SetPin(ctx, catalog, ProwlarrFeed, row.Version, Pin{Commit: "master", Tree: d.Tree}); !errors.Is(err, ErrPin) {
		t.Fatalf("bad pin = %v", err)
	}
	if _, err := SetPin(ctx, catalog, ProwlarrFeed, row.Version-1, d); !errors.Is(err, ErrVersion) {
		t.Fatalf("stale pin = %v", err)
	}
	if _, err := SetPin(ctx, catalog, "missing", 1, d); !errors.Is(err, ErrFeedNotFound) {
		t.Fatalf("missing feed pin = %v", err)
	}
	if _, err := h.updater.Update(ctx, "missing"); !errors.Is(err, ErrFeedNotFound) {
		t.Fatalf("missing feed update = %v", err)
	}
	if err := catalog.DefinitionFeed.UpdateOneID(ProwlarrFeed).SetEnabled(false).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := h.updater.Update(ctx, ProwlarrFeed); !errors.Is(err, ErrFeedDisabled) {
		t.Fatalf("disabled update = %v", err)
	}
	if _, err := Resolve(ctx, catalog, "alpha"); !errors.Is(err, ErrDefinitionNotFound) {
		t.Fatalf("resolve from disabled feed = %v", err)
	}
}
