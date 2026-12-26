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

	"github.com/gpdl49/bonnyread/internal/dotnetregex"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/store/ent/healthissue"
	"github.com/gpdl49/bonnyread/internal/store/ent/rootfolder"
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
	var movie *store.Movie
	if err := db.Transact(ctx, func(tx *store.Tx) (err error) {
		movie, err = store.CreateMovie(ctx, tx, store.MovieInput{Title: "M", Year: 2024, Slot: "1080p"})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.CatalogFile.Create().SetRootFolderID("movies").SetPath("m.mkv").SetSizeBytes(1).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.Download.Create().SetID("d1").SetItemID(movie.ID).SetReleaseTitle("R").SetReleaseID("r1").SetNzbURL("http://x/n.nzb").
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
	s, err := LoadSnapshot(ctx, db.Catalog, db.State.DB, now)
	if err != nil {
		t.Fatal(err)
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
