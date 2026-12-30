package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"context"
	"encoding/json"
	"errors"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	dto "github.com/prometheus/client_model/go"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/migrate"
	entschedule "github.com/gpdl49/bonnyread/internal/platform/store/ent/schedule"
)

// TestRestructureSnapshot runs in its own process via scripts/snapshot-restructure.
// Open assembles the real registrations on a fresh SQLite database. Workers,
// watchers and schedulers never start.
func TestRestructureSnapshot(t *testing.T) {
	path := os.Getenv("BONNYREAD_RESTRUCTURE_SNAPSHOT")
	if path == "" {
		return
	}
	config := identityConfig(t)
	config.BackupMaxAge = 24 * time.Hour
	config.Tools = map[string]string{}
	app, err := Open(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := app.Close(); err != nil {
			t.Error(err)
		}
	})

	file, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := file.Close(); err != nil {
			t.Error(err)
		}
	})
	// One record per line keeps diffs focused on the changed registration.
	enc := json.NewEncoder(file)
	record := func(section string, value any) {
		t.Helper()
		if err := enc.Encode(struct {
			Section string `json:"section"`
			Value   any    `json:"value"`
		}{section, value}); err != nil {
			t.Fatal(err)
		}
	}

	queueConfig := reflect.ValueOf(app.store.Queue).Elem().FieldByName("config").Elem()
	// River has no public worker enumeration API. Read only map keys from
	// the actual configured client. The registrar can replace this reader.
	for _, name := range snapshotMapKeys(t, queueConfig.FieldByName("Workers").Elem().FieldByName("workersMap")) {
		record("river.kind", name)
	}
	queues := queueConfig.FieldByName("Queues")
	for _, name := range snapshotMapKeys(t, queues) {
		value := queues.MapIndex(reflect.ValueOf(name))
		record("river.queue", []any{name, value.FieldByName("MaxWorkers").Int()})
	}
	scheduler := app.schedules()
	kinds := reflect.ValueOf(scheduler).Elem().FieldByName("kinds")
	for _, name := range snapshotMapKeys(t, kinds) {
		kind := kinds.MapIndex(reflect.ValueOf(name))
		opts := kind.FieldByName("UniqueOpts")
		states := opts.FieldByName("ByState")
		var stateNames []rivertype.JobState
		for i := 0; i < states.Len(); i++ {
			stateNames = append(stateNames, rivertype.JobState(states.Index(i).String()))
		}
		record("schedule.kind", schedule.Kind{
			Name: name, Queue: kind.FieldByName("Queue").String(),
			Priority: int(kind.FieldByName("Priority").Int()), MaxAttempts: int(kind.FieldByName("MaxAttempts").Int()),
			MinInterval:           time.Duration(kind.FieldByName("MinInterval").Int()),
			RescheduleOnManualRun: kind.FieldByName("RescheduleOnManualRun").Bool(),
			UniqueOpts: river.UniqueOpts{
				ByArgs: opts.FieldByName("ByArgs").Bool(), ByQueue: opts.FieldByName("ByQueue").Bool(),
				ByPeriod: time.Duration(opts.FieldByName("ByPeriod").Int()), ByState: stateNames,
				ExcludeKind: opts.FieldByName("ExcludeKind").Bool(),
			},
		})
	}
	for _, def := range app.systemSchedules() {
		record("schedule.fixed", def)
	}
	for _, def := range []schedule.Def{
		managed.BacklogRuleSchedule(&ent.BacklogRule{ID: 42, IntervalS: 600}),
		downloads.ClientPollSchedule("fixture"),
		managed.RSSSchedule(&ent.Indexer{ID: "fixture", RssIntervalMinutes: 15}, false),
		managed.RSSSchedule(&ent.Indexer{ID: "fixture", RssIntervalMinutes: 15}, true),
	} {
		record("schedule.example", def)
	}
	record("schedule.retired", managed.RetiredAutomaticScheduleKey)
	// Health definitions are persisted at Open. Keep stable configuration
	// and encoded args. Exclude run times, last job ID and node identity.
	healthRows, err := app.store.Catalog.Schedule.Query().Order(ent.Asc(entschedule.FieldID)).All(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range healthRows {
		if !strings.HasPrefix(row.ID, "health:") {
			continue
		}
		record("schedule.health", schedule.Def{
			Key: row.ID, Kind: row.JobKind, Args: json.RawMessage(row.Args),
			SpecKind: schedule.SpecKind(row.SpecKind), Spec: row.Spec, TZ: row.Tz,
			JitterPct: row.JitterPct, Overlap: schedule.Overlap(row.Overlap),
			Disabled: !row.Enabled, OwnerType: row.OwnerType, OwnerID: row.OwnerID,
		})
	}
	for _, id := range app.observability.health.CheckIDs() {
		record("health.id", id)
	}
	tasks := housekeeping.NewRegistry()
	if err := app.registrar.BindHousekeepers(tasks); err != nil {
		t.Fatal(err)
	}
	for _, task := range tasks.Tasks() {
		record("housekeeping.task", task.Name)
	}
	for _, events := range []struct {
		view  string
		types []contract.EventType
	}{{"first_live", contract.Types}, {"staged", contract.StagedTypes()}} {
		for _, typ := range events.types {
			record("event."+events.view, []any{typ.ID, typ.DataSchema, typ.Permission, typ.Admin})
		}
	}
	record("event.test", contract.Test)
	var keys []string
	// Settings currently live in typed ent rows. Record column names as
	// table-qualified keys without reading defaults, values or credentials.
	for _, table := range migrate.Tables {
		if strings.HasSuffix(table.Name, "_settings") {
			for _, column := range table.Columns {
				keys = append(keys, table.Name+"."+column.Name)
			}
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		record("settings.key", key)
	}
	for _, descriptor := range snapshotProcessMetrics(t) {
		record("metrics.process", descriptor)
	}
	app.observability.cluster.Load = func(context.Context) (metrics.Snapshot, error) {
		return metrics.Snapshot{
			DefinitionSets:   map[string]string{"fixture": "commit"},
			ProfileDatabases: map[string]metrics.ProfileDatabaseCounts{"fixture": {}},
			RSSLag:           map[string]time.Duration{"fixture": time.Second},
			Budgets:          map[metrics.BudgetKey]int{{Indexer: "fixture", Class: "automatic"}: 1},
		}, nil
	}
	families, err := app.ClusterMetrics(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, descriptor := range snapshotMetricDescriptors(families) {
		record("metrics.cluster", descriptor)
	}
}

func snapshotMapKeys(t *testing.T, value reflect.Value) []string {
	t.Helper()
	if value.Kind() != reflect.Map || value.Type().Key().Kind() != reflect.String || value.Len() == 0 {
		t.Fatal("registration map is empty or its representation changed; update the snapshot reader")
	}
	var keys []string
	for _, key := range value.MapKeys() {
		keys = append(keys, key.String())
	}
	slices.Sort(keys)
	return keys
}

func snapshotProcessMetrics(t *testing.T) []snapshotMetric {
	t.Helper()
	const fixture = "fixture"
	// Prometheus only gathers a vector after observing one label set. Seed
	// the instrumentation through its existing entry points, then discard
	// samples and label values.
	p := metrics.Default
	p.ObserveHTTP("/fixture", "GET", 200, time.Second)
	p.SetIRCNetworkUp(fixture, true, true)
	p.ObserveIRCAnnounce(fixture, "ok")
	p.ObserveProfilePull(fixture, "ok", time.Second)
	metrics.ObserveHousekeeping(fixture, "ok", 1)
	metrics.ObserveMetadataCooldown(fixture)
	metrics.ObserveMetadataRefresh(fixture, "ok")
	metrics.ObserveMetadataFeedPoll(fixture, "ok")
	series.SetWorkerPoolSize(fixture, 1)
	series.JobStarted(fixture, fixture)(series.JobCompleted)
	series.LeaseHeld(fixture, true)
	series.RateWaited(fixture, time.Second)
	series.RateDenied(fixture, series.DenialBudget)
	series.PluginCall(fixture, fixture, series.PluginTrap, time.Second)
	series.AcquisitionRequest(fixture, "rss", "", time.Second)
	series.NetworkChecked(false, "healthy", "")
	series.DownloadPolicyFired(fixture, fixture)
	series.DownloadLeftPhase(fixture, time.Second)
	series.DownloadExtracted(1, time.Second, false)
	series.DownloadHoldEnded(fixture, time.Second)
	series.DownloadClientPolled(fixture, time.Second, errors.New("fixture failure"))
	series.BacklogSearch(fixture)
	series.ImportTransfer("copy", true)
	series.ImportOutcome("movie", "ok")
	series.ImportRejection(fixture, fixture)
	series.ImportRetired(fixture)
	families, err := p.Gather()
	if err != nil {
		t.Fatal(err)
	}
	return snapshotMetricDescriptors(families)
}

type snapshotMetric struct {
	Name    string    `json:"name"`
	Type    string    `json:"type"`
	Help    string    `json:"help"`
	Labels  []string  `json:"labels,omitempty"`
	Buckets []float64 `json:"buckets,omitempty"`
}

func snapshotMetricDescriptors(families []*dto.MetricFamily) []snapshotMetric {
	var result []snapshotMetric
	for _, family := range families {
		// Go and OS process collectors are owned by dependencies and differ
		// between toolchains and platforms.
		if !strings.HasPrefix(family.GetName(), "bonnyread_") {
			continue
		}
		descriptor := snapshotMetric{Name: family.GetName(), Type: family.GetType().String(), Help: family.GetHelp()}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				descriptor.Labels = append(descriptor.Labels, label.GetName())
			}
			for _, bucket := range metric.GetHistogram().GetBucket() {
				descriptor.Buckets = append(descriptor.Buckets, bucket.GetUpperBound())
			}
		}
		slices.Sort(descriptor.Labels)
		descriptor.Labels = slices.Compact(descriptor.Labels)
		slices.Sort(descriptor.Buckets)
		descriptor.Buckets = slices.Compact(descriptor.Buckets)
		result = append(result, descriptor)
	}
	slices.SortFunc(result, func(a, b snapshotMetric) int { return strings.Compare(a.Name, b.Name) })
	return result
}
