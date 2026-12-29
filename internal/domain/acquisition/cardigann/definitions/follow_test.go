package definitions

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/definitionset"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestDefinitionFollowSQLite(t *testing.T) {
	s, err := store.Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	followConformance(t, s)
}

func TestDefinitionFollowPostgres(t *testing.T) {
	s, err := store.OpenConfigured(t.Context(), t.TempDir(), store.PostgreSQL(storetest.PostgresDSN(t)), store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	followConformance(t, s)
}

// apiStub is a synthetic GitHub API whose master is head.
func (h *harness) apiStub(head *string) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		last := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		reply := func(v any) { _ = json.NewEncoder(w).Encode(v) }
		type object = map[string]any
		// Tree ids of the levels are the commit sha with a marker.
		level := func(sha, mark string) string { return mark + sha[1:] }
		switch {
		case *head == "":
			http.Error(w, "rate limited", http.StatusForbidden)
		case last == "commits":
			reply([]object{{"sha": *head, "commit": object{"tree": object{"sha": level(*head, "0")}}}})
		case last == level(*head, "0"):
			reply(object{"tree": []object{{"path": "definitions", "type": "tree", "sha": level(*head, "1")}}})
		case last == level(*head, "1"):
			reply(object{"tree": []object{{"path": "v11", "type": "tree", "sha": h.commits[*head].pin(h.t).Tree}}})
		default:
			http.NotFound(w, r)
		}
	}))
	h.t.Cleanup(srv.Close)
	h.updater.APIOrigin = srv.URL
	h.updater.APIClient = func(context.Context) (*httpx.Client, error) {
		return httpx.New(httpx.Policy{Purpose: "definitions", Host: "test", Class: httpx.AdminConfigured, Timeout: 10 * time.Second,
			DisableRetries: true})
	}
}

func followConformance(t *testing.T, s *store.Store) {
	ctx := t.Context()
	catalog := s.Catalog
	if err := EnsureDefaultFeeds(ctx, catalog); err != nil {
		t.Fatal(err)
	}
	row, err := catalog.DefinitionFeed.Get(ctx, ProwlarrFeed)
	if err != nil || !row.Follow {
		t.Fatalf("primary feed = %+v, %v", row, err)
	}
	overlay, err := catalog.DefinitionFeed.Get(ctx, JackettFeed)
	if err != nil || overlay.Enabled || !overlay.Follow || overlay.SchemaVersion != nil || overlay.Precedence <= row.Precedence ||
		overlay.PinnedCommit != "" || overlay.Path != "src/Jackett.Common/Definitions" {
		t.Fatalf("overlay feed = %+v, %v", overlay, err)
	}
	h := newHarness(t, s)
	head := ""
	h.apiStub(&head)

	if _, err := h.updater.Update(ctx, ProwlarrFeed); !errors.Is(err, feed.ErrRef) {
		t.Fatalf("unreachable API = %v", err)
	}
	row, _ = catalog.DefinitionFeed.Get(ctx, ProwlarrFeed)
	if row.LastError == "" || row.PinnedCommit != DefaultPin.Commit {
		t.Fatalf("feed after API failure = %+v", row)
	}

	old := "id: moved\nname: moved\nlinks: [https://moved.invalid/]\ncaps: {}\nsearch:\n  paths: [{path: \"a\"}]\n"
	a := h.add("a", map[string]string{"moved.yml": old, "oldname.yml": body("oldname", "o1"),
		"gone.yml": body("gone", "g1"), "held.yml": body("held", "h1"), "unused.yml": body("unused", "u1")})
	head = a.Commit
	out, err := h.updater.Update(ctx, ProwlarrFeed)
	if err != nil || !out.Changed || !out.Fetched || out.Commit != a.Commit {
		t.Fatalf("follow a = %+v, %v", out, err)
	}
	row, _ = catalog.DefinitionFeed.Get(ctx, ProwlarrFeed)
	if !row.Follow || row.PinnedCommit != a.Commit || row.PinnedTree != a.Tree || row.LastError != "" {
		t.Fatalf("feed after a = %+v", row)
	}
	// An unmoved ref costs no download.
	if out, err = h.updater.Update(ctx, ProwlarrFeed); err != nil || out.Changed || h.fetches.Load() != 1 {
		t.Fatalf("repeat = %+v, %v", out, err)
	}

	held, err := Resolve(ctx, catalog, "held")
	if err != nil {
		t.Fatal(err)
	}
	gone, err := Resolve(ctx, catalog, "gone")
	if err != nil {
		t.Fatal(err)
	}
	add := func(id, defID, base, pin string) {
		if err := catalog.Indexer.Create().SetID(id).SetName(id).SetDriver(indexer.DriverCardigann).SetBaseURL(base).
			SetDefinitionID(defID).SetDefinitionPin(pin).SetMovieCategories([]int{}).SetTags([]string{}).
			SetSearchParameters(map[string][]string{}).SetLimits(acquisition.Limits{}).Exec(ctx); err != nil {
			t.Fatal(err)
		}
		if err := catalog.IndexerState.Create().SetIndexerID(id).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	add("renamed", "oldname", "https://oldname.invalid/", "")
	add("relinked", "moved", "https://OLD.moved.invalid", "")
	add("custom", "moved", "https://mirror.invalid/", "")
	add("removed", "gone", "https://gone.invalid/", "")
	add("pinned", "held", "https://held.invalid/", held.SHA256)

	// The next commit renames oldname, moves a site, drops gone and changes held.
	next := "id: moved\nname: moved\nlinks: [https://new.moved.invalid/]\nlegacylinks: [https://old.moved.invalid/]\n" +
		"caps: {}\nsearch:\n  paths: [{path: \"a\"}]\n"
	files := map[string]string{"moved.yml": next, "newname.yml": body("newname", "o2") + "replaces: [oldname]\n",
		"held.yml": body("held", "h2")}
	b := h.add("b", files)
	head = b.Commit
	if _, err = h.updater.Update(ctx, ProwlarrFeed); err != nil {
		t.Fatal(err)
	}
	check := func(id, defID, base string, version int) {
		t.Helper()
		got, err := catalog.Indexer.Get(ctx, id)
		if err != nil || got.DefinitionID != defID || got.BaseURL != base || got.Version != version {
			t.Fatalf("%s = %s %s v%d, %v", id, got.DefinitionID, got.BaseURL, got.Version, err)
		}
	}
	check("renamed", "newname", "https://oldname.invalid/", 2)
	check("relinked", "moved", "https://new.moved.invalid/", 2)
	check("custom", "moved", "https://mirror.invalid/", 1)
	check("removed", "gone", "https://gone.invalid/", 1)
	check("pinned", "held", "https://held.invalid/", 1)

	// Many commits later the pinned and last-known bodies are still there,
	// and nothing else from the first set.
	for i, sha := range []string{"c", "d", "e", "f"} {
		files["held.yml"] = body("held", "h"+string(rune('3'+i)))
		head = h.add(sha, files).Commit
		if _, err = h.updater.Update(ctx, ProwlarrFeed); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := Resolve(ctx, catalog, "gone"); err != nil || got.SHA256 != gone.SHA256 || !got.Fallback {
		t.Fatalf("removed definition = %+v, %v", got, err)
	}
	if got, err := ResolveFor(ctx, catalog, "held", held.SHA256); err != nil || got.SHA256 != held.SHA256 {
		t.Fatalf("pinned body = %+v, %v", got, err)
	}
	if _, err := Resolve(ctx, catalog, "unused"); !errors.Is(err, ErrDefinitionNotFound) {
		t.Fatalf("unused removed definition = %v", err)
	}
	first, err := catalog.DefinitionSet.Query().Where(definitionset.CommitEQ(a.Commit)).Only(ctx)
	if err != nil || first.Status != definitionset.StatusPruned {
		t.Fatalf("first set = %+v, %v", first, err)
	}
	if n, _ := first.QueryDefinitions().Count(ctx); n != 2 {
		t.Fatalf("first set keeps %d bodies", n)
	}
	// Going back to a pruned commit fetches it again, whole.
	before := h.fetches.Load()
	head = a.Commit
	if out, err = h.updater.Update(ctx, ProwlarrFeed); err != nil || !out.Fetched || h.fetches.Load() != before+1 {
		t.Fatalf("back to a = %+v, %v", out, err)
	}
	if got, err := Resolve(ctx, catalog, "unused"); err != nil || got.Fallback {
		t.Fatalf("unused after refetch = %+v, %v", got, err)
	}

	// Without a schema version a file must load in the engine.
	overlay, err = SetOptions(ctx, catalog, JackettFeed, overlay.Version, ptr(true), nil)
	if err != nil || !overlay.Enabled {
		t.Fatalf("enable overlay = %+v, %v", overlay, err)
	}
	if _, err := SetOptions(ctx, catalog, JackettFeed, overlay.Version, nil, ptr(false)); !errors.Is(err, ErrPin) {
		t.Fatalf("unfollow without a commit = %v", err)
	}
	if _, err := SetOptions(ctx, catalog, JackettFeed, overlay.Version-1, ptr(false), nil); !errors.Is(err, ErrVersion) {
		t.Fatalf("stale options = %v", err)
	}
}

func ptr[T any](v T) *T { return &v }
