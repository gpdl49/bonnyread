package metrics

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
	"github.com/gpdl49/bonnyread/internal/platform/node"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/healthissue"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

func text(t *testing.T, gather func() ([]byte, error)) string {
	t.Helper()
	body, err := gather()
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestHousekeepingMetrics(t *testing.T) {
	p := NewProcess()
	ObserveHousekeeping("probe", "ok", 2)
	body := text(t, func() ([]byte, error) {
		families, err := p.Gather()
		if err != nil {
			return nil, err
		}
		var out bytes.Buffer
		err = WriteText(&out, families, nil)
		return out.Bytes(), err
	})
	if !strings.Contains(body, `bonnyread_housekeeping_tasks_total{name="probe",outcome="ok"} 1`) {
		t.Fatalf("missing task counter: %s", body)
	}
	if !strings.Contains(body, `bonnyread_housekeeping_rows_deleted_total{name="probe"} 2`) {
		t.Fatalf("missing deleted counter: %s", body)
	}
}

func TestRegexMetricsExposition(t *testing.T) {
	p := NewProcess()
	cache := dotnetregex.NewCache(1)
	pathological, err := cache.Compile(`^(a+)+$`)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := pathological.Match(dotnetregex.NewText(strings.Repeat("a", 5000) + "!")); !errors.Is(err, dotnetregex.ErrTimeout) {
		t.Fatalf("timeout err = %v", err)
	}
	_, _ = cache.Compile(`\p{IsGreek}x`)
	_, _ = cache.Compile("other")
	body := text(t, func() ([]byte, error) {
		families, err := p.Gather()
		if err != nil {
			return nil, err
		}
		var out bytes.Buffer
		err = WriteText(&out, families, nil)
		return out.Bytes(), err
	})
	for _, want := range []string{
		`bonnyread_regex_timeouts_total{source="dotnetregex"} 1`,
		`bonnyread_regex_timeouts_total{source="cardigann"} 0`,
		"bonnyread_regex_slow_patterns_total 1",
		"bonnyread_regex_cache_evictions_total 2",
		"bonnyread_regex_cache_entries ",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("exposition lacks %q\n%s", want, body)
		}
	}
}

func TestCardigannTimeoutMetric(t *testing.T) {
	p := NewProcess()
	replacement, err := dotnetregex.CompileReplacement(`^ok|(?:a|aa)+$`, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := replacement.Replace("ok"+strings.Repeat("a", 4096)+"!", 8192, time.Now().Add(5*time.Second)); !errors.Is(err, dotnetregex.ErrTimeout) {
		t.Fatalf("replacement timeout err = %v", err)
	}
	families, err := p.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != "bonnyread_regex_timeouts_total" {
			continue
		}
		for _, metric := range family.GetMetric() {
			for _, label := range metric.GetLabel() {
				if label.GetName() == "source" && label.GetValue() == "cardigann" && metric.GetCounter().GetValue() == 1 {
					return
				}
			}
		}
	}
	t.Fatal("missing Cardigann timeout increment")
}

func TestProcessExposition(t *testing.T) {
	p := NewProcess()
	p.ObserveHTTP("/api/v1/jobs/{jobId}", "GET", 403, 20*time.Millisecond)
	p.ObserveHTTP("/api/v1/jobs/{jobId}", "GET", 0, time.Millisecond)
	body := text(t, func() ([]byte, error) {
		families, err := p.Gather()
		if err != nil {
			return nil, err
		}
		var out bytes.Buffer
		err = WriteText(&out, families, nil)
		return out.Bytes(), err
	})
	for _, want := range []string{
		`bonnyread_http_requests_total{method="GET",route="/api/v1/jobs/{jobId}",status_class="4xx"} 1`,
		`bonnyread_http_requests_total{method="GET",route="/api/v1/jobs/{jobId}",status_class="unknown"} 1`,
		`bonnyread_http_request_duration_seconds_count{method="GET",route="/api/v1/jobs/{jobId}"} 2`,
		"go_goroutines ", "go_memstats_alloc_bytes ",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("exposition lacks %q", want)
		}
	}
}

func TestRedactor(t *testing.T) {
	r := &Redactor{}
	r.Add("", "abc", "configured-key-1234", "configured-key-1234-longer")
	got := r.String("a configured-key-1234-longer and configured-key-1234, Bearer brk_01h_secret and brd_x-y abc")
	want := "a [REDACTED] and [REDACTED], Bearer [REDACTED] and [REDACTED] abc"
	if got != want {
		t.Fatalf("got %q\nwant %q", got, want)
	}
}

func TestClusterCachesForTTL(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	loads := 0
	var fail error
	c := &Cluster{
		Checks: []string{"roots"}, Queues: []string{"default"},
		Now: func() time.Time { return now },
		Load: func(context.Context) (Snapshot, error) {
			loads++
			if fail != nil {
				return Snapshot{}, fail
			}
			return Snapshot{Movies: loads, HealthIssues: map[HealthKey]int{{"jobs", "warning"}: 2}}, nil
		},
	}
	render := func() string {
		t.Helper()
		families, err := c.Gather(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := WriteText(&out, families, nil); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	first := render()
	now = now.Add(ClusterTTL - time.Second)
	if render() != first || loads != 1 {
		t.Fatalf("reloaded within TTL (%d loads)", loads)
	}
	now = now.Add(2 * time.Second)
	if second := render(); !strings.Contains(second, "bonnyread_movies 2") || loads != 2 {
		t.Fatalf("not reloaded after TTL (%d loads):\n%s", loads, second)
	}
	for _, want := range []string{
		"bonnyread_nodes_live 0",
		`bonnyread_health_issues{check="roots",severity="error"} 0`,
		`bonnyread_health_issues{check="jobs",severity="warning"} 2`,
		`bonnyread_jobs{queue="default",state="available"} 0`,
		`bonnyread_jobs_oldest_available_seconds{queue="default"} 0`,
		`bonnyread_downloads{phase="importing"} 0`,
		"bonnyread_media_files 0",
	} {
		if !strings.Contains(first, want) {
			t.Errorf("snapshot lacks %q", want)
		}
	}
	fail = errors.New("database locked")
	now = now.Add(ClusterTTL)
	if _, err := c.Gather(t.Context()); err == nil {
		t.Fatal("load failure hidden")
	}
}

func TestLoadSnapshot(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.ConfigureQueue(river.NewWorkers()); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	db.Catalog.RootFolder.Create().SetID("movies").SetPath(t.TempDir()).SetMediaKind(rootfolder.MediaKindMovie).SetMarker(uuid.New()).
		SetDefaultImport(true).ExecX(ctx)
	if err := db.Transact(ctx, func(tx *store.Tx) (err error) {
		_, err = store.CreateMovie(ctx, tx, store.MovieInput{Title: "M", Year: 2024, Slot: "1080p"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.CatalogFile.Create().SetRootFolderID("movies").SetPath("m.mkv").SetSizeBytes(1).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.Download.Create().SetID("d1").SetReleaseTitle("R").SetReleaseID("r1").SetNzbURL("http://x/n.nzb").
		SetPhase(download.PhaseImportBlocked).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	for _, severity := range []healthissue.Severity{healthissue.SeverityError, healthissue.SeverityError} {
		if err := db.Catalog.HealthIssue.Create().SetCheckID("roots").SetCode("platform.root_missing").
			SetSubject(string(severity) + time.Now().String()).SetSeverity(severity).SetFirstSeen(now).SetLastSeen(now).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Catalog.HealthIssue.Create().SetCheckID("roots").SetCode("platform.root_space").SetSubject("x").
		SetSeverity(healthissue.SeverityWarning).SetFirstSeen(now).SetLastSeen(now).SetResolvedAt(now).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.State.DB.ExecContext(ctx, `INSERT INTO river_job (args, kind, max_attempts, queue, state, scheduled_at, metadata, tags)
		VALUES ('{}', 'k', 1, 'default', 'available', ?, '{}', '[]')`, now.Add(-90*time.Second).Format("2006-01-02T15:04:05.000Z")); err != nil {
		t.Fatal(err)
	}
	if err := (&node.Registry{DB: db.State.DB, ID: "node-a", Hostname: "a", Version: "test"}).Register(ctx); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"rss-a", "rss-never"} {
		db.Catalog.Indexer.Create().SetID(id).SetName(id).SetDriver("torznab").SetBaseURL("https://tracker.invalid").
			SetEnableRss(true).SetMovieCategories([]int{2000}).SetTags([]string{}).SetSearchParameters(map[string][]string{}).
			SetLimits(acquisition.Limits{}).ExecX(ctx)
	}
	db.Catalog.IndexerState.Create().SetIndexerID("rss-a").
		SetFacets(map[string]acquisition.FacetState{"rss": {State: "ok", LastSuccess: now.Add(-5 * time.Minute)}}).ExecX(ctx)
	db.Catalog.IndexerState.Create().SetIndexerID("rss-never").ExecX(ctx)
	s, err := LoadSnapshot(ctx, db.Catalog, db.State.DB, now)
	if err != nil {
		t.Fatal(err)
	}
	if s.NodesLive != 1 || len(s.RSSLag) != 1 || s.RSSLag["rss-a"] < 299*time.Second || s.RSSLag["rss-a"] > 301*time.Second {
		t.Fatalf("nodes live %d, rss lag %v", s.NodesLive, s.RSSLag)
	}
	if s.Movies != 1 || s.MediaFiles != 1 || s.Downloads["import_blocked"] != 1 ||
		s.HealthIssues[HealthKey{"roots", "error"}] != 2 || s.HealthIssues[HealthKey{"roots", "warning"}] != 0 ||
		s.Jobs[JobKey{"default", "available"}] != 1 {
		t.Fatalf("snapshot %+v", s)
	}
	if age := s.OldestAvailable["default"]; age < 89*time.Second || age > 91*time.Second {
		t.Fatalf("oldest available %v", age)
	}
}

// TestClusterAreaGauges renders the PLT-097 and ACQ-161 cluster gauges.
func TestClusterAreaGauges(t *testing.T) {
	c := &Cluster{Load: func(context.Context) (Snapshot, error) {
		return Snapshot{
			NodesLive: 2,
			RSSLag:    map[string]time.Duration{"idx-1": 90 * time.Second},
			Budgets:   map[BudgetKey]int{{"idx-1", "rss"}: 7, {"idx-1", "grab"}: 0},
		}, nil
	}}
	families, err := c.Gather(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := WriteText(&out, families, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"bonnyread_nodes_live 2",
		`bonnyread_acquisition_rss_lag_seconds{indexer="idx-1"} 90`,
		`bonnyread_acquisition_budget_remaining{class="rss",indexer="idx-1"} 7`,
		`bonnyread_acquisition_budget_remaining{class="grab",indexer="idx-1"} 0`,
	} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("cluster exposition lacks %q", want)
		}
	}
}

// TestProcessSeriesScrape records into every series family and checks that
// /metrics exposes each under the name the specification gives (PLT-096,
// ACQ-117, EVL-105, DLD-123, IMP-091), with only bounded labels.
func TestProcessSeriesScrape(t *testing.T) {
	p := NewProcess()
	series.SetWorkerPoolSize("scrape", 2)
	series.JobStarted("scrape.kind", "scrape")(series.JobCompleted)
	series.JobEnded(time.Now().Add(-time.Minute), time.Now())
	series.LeaseHeld("scrape:lease", true)
	defer series.LeaseHeld("scrape:lease", false)
	defer series.SSEOpened()()
	series.ListenReconnect()
	series.RateWaited("scrape:key", time.Second)
	series.RateDenied("scrape:key", series.DenialBudget)
	series.PluginCall("scrape.plugin", "bonny_search", series.PluginTrap, time.Millisecond)
	series.AcquisitionRequest("idx", "rss", "", time.Second)
	for _, stage := range []string{series.StageParse, series.StageMatch, series.StageCF, series.StageTotal} {
		series.EvaluationStage(stage, time.Microsecond)
	}
	series.EvaluationEnrichment(time.Second, true)
	series.EvaluationGrabConflict()
	series.DownloadPolicyFired("no_progress", "fail")
	series.DownloadLeftPhase("downloading", time.Minute)
	series.DownloadExtracted(10, time.Second, false)
	series.DownloadHoldEnded("released", time.Minute)
	series.DownloadClientPolled("qbittorrent", time.Millisecond, errors.New("down"))
	series.DownloadSeedingMet(1.5)
	series.DownloadOrphanQuarantined(5)
	series.BacklogSearch("backlog")
	series.BacklogSearchGrabs(1)
	series.BacklogCycleUpgrades(2)
	series.ImportTransfer("copy", true)
	series.ImportOutcome("movie", "imported")
	series.ImportRejection("NotQualityUpgrade", "imported")
	series.ImportRetired("recycle_bin")

	families, err := p.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := WriteText(&out, families, nil); err != nil {
		t.Fatal(err)
	}
	body := out.String()
	for _, want := range []string{
		`bonnyread_jobs_executed_total{kind="scrape.kind",outcome="completed",queue="scrape"} 1`,
		`bonnyread_job_duration_seconds_count{kind="scrape.kind"} 1`,
		"bonnyread_job_abandoned_total ",
		`bonnyread_worker_pool_size{queue="scrape"} 2`,
		`bonnyread_worker_pool_busy{queue="scrape"} 0`,
		`bonnyread_worker_pool_utilisation{queue="scrape"} 0`,
		`bonnyread_lease_held{name="scrape:lease"} 1`,
		"bonnyread_sse_connections ",
		"bonnyread_listen_reconnects_total ",
		`bonnyread_ratelimit_waits_total{key="scrape:key"} 1`,
		`bonnyread_ratelimit_wait_seconds_total{key="scrape:key"} 1`,
		`bonnyread_ratelimit_denials_total{key="scrape:key",reason="budget"} 1`,
		`bonnyread_plugin_calls_total{export="bonny_search",outcome="trap",plugin="scrape.plugin"} 1`,
		`bonnyread_plugin_traps_total{plugin="scrape.plugin"} 1`,
		`bonnyread_plugin_call_duration_seconds_count{export="bonny_search",plugin="scrape.plugin"} 1`,
		`bonnyread_acquisition_requests_total{class="none",facet="rss",indexer="idx",outcome="ok"}`,
		`bonnyread_acquisition_request_seconds_count{facet="rss",indexer="idx"}`,
		"bonnyread_evaluation_parse_seconds_count ",
		"bonnyread_evaluation_match_seconds_count ",
		"bonnyread_evaluation_cf_seconds_count ",
		"bonnyread_evaluation_total_seconds_count ",
		"bonnyread_evaluation_enrich_seconds_count ",
		"bonnyread_evaluation_deadline_exceeded_total ",
		"bonnyread_evaluation_grab_conflicts_total ",
		`bonnyread_download_policy_firings_total{action="fail",condition="no_progress"}`,
		`bonnyread_download_phase_seconds_count{phase="downloading"}`,
		"bonnyread_download_extraction_bytes_total ",
		`bonnyread_download_extraction_seconds_count{outcome="ok"}`,
		`bonnyread_download_processing_hold_seconds_count{outcome="released"}`,
		`bonnyread_download_client_poll_seconds_count{client="qbittorrent"}`,
		`bonnyread_download_client_poll_errors_total{client="qbittorrent"}`,
		"bonnyread_download_seed_ratio_count ",
		"bonnyread_download_orphan_bytes_quarantined_total ",
		`bonnyread_backlog_searches_total{lane="backlog"}`,
		"bonnyread_backlog_grabs_per_search_count ",
		"bonnyread_backlog_upgrades_per_cycle_count ",
		`bonnyread_import_transfers_total{method="copy"}`,
		"bonnyread_import_copy_fallback_total ",
		`bonnyread_import_outcomes_total{kind="movie",status="imported"}`,
		`bonnyread_import_rejections_total{code="NotQualityUpgrade",next="imported"}`,
		`bonnyread_import_retired_files_total{destination="recycle_bin"}`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("exposition lacks %q", want)
		}
	}
	for _, family := range families {
		if !strings.HasPrefix(family.GetName(), "bonnyread_") && !strings.HasPrefix(family.GetName(), "go_") &&
			!strings.HasPrefix(family.GetName(), "process_") {
			t.Errorf("family %s lacks the bonnyread_ prefix (PLT-098)", family.GetName())
		}
	}
}
