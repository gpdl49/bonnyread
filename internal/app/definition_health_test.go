package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/riverqueue/river"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

func definitionIssues(ctx context.Context, t *testing.T, app *App) []string {
	t.Helper()
	issues, err := app.managed.DefinitionHealth().Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, issue := range issues {
		out = append(out, issue.Code+" "+issue.Subject)
	}
	slices.Sort(out)
	return out
}

func TestDefinitionPinNoticesAndHealth(t *testing.T) {
	app := openIndexerTestApp(t)
	ctx := t.Context()
	storeTestDefinitionsAt(t, app, "1", map[string]string{"sandpiper.yml": sandpiperDefinition})

	definitionID := "sandpiper"
	create := func(name string) gen.Indexer {
		row, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{Name: name, Driver: "cardigann",
			BaseUrl: "https://sandpiper.invalid/", DefinitionId: &definitionID})
		if err != nil {
			t.Fatal(err)
		}
		return row
	}
	follower, pinned := create("Follower"), create("Pinned")
	if follower.DefinitionUsed == nil || follower.DefinitionPin != nil {
		t.Fatalf("created = %+v", follower)
	}
	first := *follower.DefinitionUsed
	update := func(id string, input gen.IndexerUpdate) (gen.Indexer, error) {
		_, tag, err := app.GetIndexer(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		row, _, err := app.UpdateIndexer(ctx, id, tag, input)
		return row, err
	}
	unknown := strings.Repeat("0", 64)
	var problem *httpapi.Problem
	if _, err := update(pinned.Id.String(), gen.IndexerUpdate{DefinitionPin: &unknown}); !errors.As(err, &problem) || problem.Status != 400 {
		t.Fatalf("unknown pin = %v", err)
	}
	if got, err := update(pinned.Id.String(), gen.IndexerUpdate{DefinitionPin: &first}); err != nil ||
		got.DefinitionPin == nil || *got.DefinitionPin != first {
		t.Fatalf("pin = %+v, %v", got, err)
	}
	if got := definitionIssues(ctx, t, app); len(got) != 0 {
		t.Fatalf("healthy issues = %v", got)
	}

	use := func(id string) string {
		row, err := managed.ReadIndexer(ctx, app.store.Catalog, id)
		if err != nil {
			t.Fatal(err)
		}
		client, err := app.managed.OutboundIndexer(ctx, row, "interactive")
		if err != nil {
			t.Fatal(err)
		}
		client.CloseIdleConnections()
		got, _, err := app.GetIndexer(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return *got.DefinitionUsed
	}
	storeTestDefinitionsAt(t, app, "2", map[string]string{"sandpiper.yml": sandpiperDefinition + "# revised\n"})
	if use(follower.Id.String()) == first || use(pinned.Id.String()) != first {
		t.Fatal("the follower must move and the pinned indexer stay")
	}
	want := []string{"indexer_definition_changed " + follower.Id.String()}
	if got := definitionIssues(ctx, t, app); !slices.Equal(got, want) {
		t.Fatalf("after revision = %v", got)
	}

	storeTestDefinitionsAt(t, app, "3", map[string]string{"sandpiper.yml": "id: sandpiper\n"})
	want = []string{"definition_files_invalid " + definitions.ProwlarrFeed,
		"indexer_definition_changed " + follower.Id.String(), "indexer_definition_invalid " + follower.Id.String()}
	if got := definitionIssues(ctx, t, app); !slices.Equal(got, want) {
		t.Fatalf("invalid = %v", got)
	}

	storeTestDefinitionsAt(t, app, "4", map[string]string{"other.yml": "id: other\n"})
	want = []string{"definition_files_invalid " + definitions.ProwlarrFeed,
		"indexer_definition_changed " + follower.Id.String(), "indexer_definition_removed " + follower.Id.String()}
	if got := definitionIssues(ctx, t, app); !slices.Equal(got, want) {
		t.Fatalf("removed = %v", got)
	}
	if use(pinned.Id.String()) != first {
		t.Fatal("the pinned body was lost")
	}
	// Choosing to follow again clears the pin.
	empty := ""
	if got, err := update(pinned.Id.String(), gen.IndexerUpdate{DefinitionPin: &empty}); err != nil || got.DefinitionPin != nil {
		t.Fatalf("unpin = %+v, %v", got, err)
	}

	snapshot, err := metrics.LoadSnapshot(ctx, app.store.Catalog, app.store.State.DB, time.Now())
	if err != nil || snapshot.DefinitionSets[definitions.ProwlarrFeed] != strings.Repeat("4", 40) {
		t.Fatalf("metric snapshot = %v, %v", snapshot.DefinitionSets, err)
	}
}

func TestDefinitionFollowSchedule(t *testing.T) {
	app := openIndexerTestApp(t)
	ctx := t.Context()
	// The follow check is an hourly system schedule (ACQ-044, PLT-046).
	system, err := app.store.Catalog.Schedule.Get(ctx, managed.DefinitionsFollowSchedule.Key)
	if err != nil || system.JobKind != "definitions_follow" || system.Spec != "20 * * * *" || !system.System || !system.Enabled {
		t.Fatalf("follow schedule = %+v, %v", system, err)
	}
	queued := func() (n int) {
		if err := app.store.State.DB.QueryRowContext(ctx, "SELECT count(*) FROM river_job WHERE kind = 'definitions_update'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	tick := func() {
		if err := app.managed.DefinitionFollowWorker().Work(ctx, &river.Job[managed.DefinitionsFollowArgs]{}); err != nil {
			t.Fatal(err)
		}
	}
	// Only the enabled feed is queued, once while its job is pending.
	tick()
	tick()
	if _, err := app.RefreshDefinitionFeed(ctx, definitions.ProwlarrFeed); err != nil {
		t.Fatal(err)
	}
	if queued() != 1 {
		t.Fatalf("queued = %d", queued())
	}
	feeds, err := app.ListDefinitionFeeds(ctx)
	if err != nil {
		t.Fatal(err)
	}
	enabled := true
	var problem *httpapi.Problem
	if _, err := app.UpdateDefinitionFeed(ctx, definitions.JackettFeed, "stale",
		gen.DefinitionFeedUpdate{Enabled: &enabled}); !errors.As(err, &problem) || problem.Status != 412 {
		t.Fatalf("stale = %v", err)
	}
	got, err := app.UpdateDefinitionFeed(ctx, definitions.JackettFeed, httpapi.NamingETag(feeds[1].Version),
		gen.DefinitionFeedUpdate{Enabled: &enabled})
	if err != nil || !got.Enabled || queued() != 2 {
		t.Fatalf("enable = %+v, %v (queued %d)", got, err, queued())
	}
	// A feed checked today is not queued again.
	if _, err := app.store.State.DB.ExecContext(ctx, "DELETE FROM river_job"); err != nil {
		t.Fatal(err)
	}
	if err := app.store.Catalog.DefinitionFeed.Update().SetLastChecked(time.Now().UTC()).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	tick()
	if queued() != 0 {
		t.Fatalf("queued after a check = %d", queued())
	}
}
