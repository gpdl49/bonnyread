package customformat

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series/seriestest"
)

func ptr(v float64) *float64 { return &v }

// Invented formats in the shape of a PCD database: a release-group tier,
// a "must not contain" format and an enrichment-dependent size format.
func formats() []Format {
	return []Format{
		{Name: "Tier 1", Conditions: []cond.Condition{
			{Name: "1080p", Type: cond.Resolution, Values: []string{"1080p"}, Required: true},
			{Name: "Bluray", Type: cond.Source, Values: []string{"bluray"}, Required: true},
			{Name: "QUAYSIDE", Type: cond.ReleaseGroup, Patterns: []string{`(?<=^|[\s.-])QUAYSIDE\b`}},
			{Name: "TIDEPOOL", Type: cond.ReleaseGroup, Patterns: []string{`(?<=^|[\s.-])TIDEPOOL\b`}},
		}},
		{Name: "x265", Conditions: []cond.Condition{
			{Name: "x265", Type: cond.ReleaseTitle, Patterns: []string{`[xh][ ._-]?265|\bHEVC\b`}},
		}},
		{Name: "Not Remux", Conditions: []cond.Condition{
			{Name: "remux", Type: cond.QualityModifier, Values: []string{"remux"}, Negate: true, Required: true},
		}},
		{Name: "Big", Conditions: []cond.Condition{
			{Name: "size", Type: cond.Size, Min: ptr(10e9), Required: true},
		}},
		{Name: "Freeleech", Conditions: []cond.Condition{
			{Name: "fl", Type: cond.IndexerFlag, Values: []string{"freeleech"}},
		}},
	}
}

func movieFacts(t *testing.T, title string, base cond.Facts) *cond.Facts {
	t.Helper()
	f, err := facts.Movie(arr.Engine{}, title, base, facts.Item{})
	if err != nil {
		t.Fatal(err)
	}
	return &f
}

func TestEvaluateMovieRelease(t *testing.T) {
	index := Compile(formats(), Options{Cache: dotnetregex.NewCache(16)})
	if index.Len() != 5 || len(index.Problems()) != 0 {
		t.Fatalf("compiled %d, problems %v", index.Len(), index.Problems())
	}
	f := movieFacts(t, "Lantern.Harbor.2021.1080p.BluRay.DTS.x265-QUAYSIDE", cond.Facts{})
	result := index.Evaluate(context.Background(), cond.NewInput(f), false)
	if want := []string{"Not Remux", "Tier 1", "x265"}; !slices.Equal(result.Matched, want) {
		t.Fatalf("matched %v, want %v", result.Matched, want)
	}
	if !result.Contains("Tier 1") || result.Contains("Big") {
		t.Fatal("Contains disagrees with Matched")
	}
	// Size and flags are unknown for a plain feed, so those formats wait.
	var undetermined []string
	for _, u := range result.Undetermined {
		undetermined = append(undetermined, u.Format)
	}
	if !slices.Equal(undetermined, []string{"Big", "Freeleech"}) {
		t.Fatalf("undetermined %v", undetermined)
	}
	if got := Score(result, map[string]int{"Tier 1": 1500, "x265": -10000, "Not Remux": 0, "Big": 5}); got != -8500 {
		t.Fatalf("score = %d", got)
	}

	f = movieFacts(t, "Lantern.Harbor.2021.1080p.WEB-DL.DDP5.1.H.264-QUAYSIDE", cond.Facts{
		Size: cond.Is(int64(12e9)), IndexerFlags: cond.Is(cond.IndexerFlags{DownloadFactor: 1, UploadFactor: 1}),
	})
	result = index.Evaluate(context.Background(), cond.NewInput(f), false)
	if want := []string{"Big", "Not Remux"}; !slices.Equal(result.Matched, want) || result.Undetermined != nil {
		t.Fatalf("matched %v, undetermined %v", result.Matched, result.Undetermined)
	}
	t.Run("required indexer flags", func(t *testing.T) {
		index := Compile([]Format{
			{Name: "Golden", Conditions: []cond.Condition{
				{Name: "must be golden", Type: cond.IndexerFlag, Values: []string{"ptp_golden"}, Required: true},
			}},
			{Name: "Not golden", Conditions: []cond.Condition{
				{Name: "must not be golden", Type: cond.IndexerFlag, Values: []string{"ptp_golden"}, Required: true, Negate: true},
			}},
		}, Options{})
		for _, tt := range []struct {
			flags []string
			want  string
		}{
			{[]string{"golden"}, "Golden"},
			{nil, "Not golden"},
		} {
			input := cond.Facts{IndexerFlags: cond.Is(cond.IndexerFlags{Set: tt.flags, DownloadFactor: 1, UploadFactor: 1})}
			got := index.Evaluate(t.Context(), cond.NewInput(&input), false).Matched
			if !slices.Equal(got, []string{tt.want}) {
				t.Fatalf("matched %v, want %q", got, tt.want)
			}
		}
	})
}

func TestExplainTraces(t *testing.T) {
	index := Compile(formats(), Options{Cache: dotnetregex.NewCache(16)})
	f := movieFacts(t, "Lantern.Harbor.2021.2160p.UHD.BluRay.REMUX.HEVC-TIDEPOOL", cond.Facts{})
	result := index.Evaluate(context.Background(), cond.NewInput(f), true)
	if len(result.Traces) != index.Len() {
		t.Fatalf("%d traces for %d formats", len(result.Traces), index.Len())
	}
	tier := result.Traces[slices.IndexFunc(result.Traces, func(tr Trace) bool { return tr.Format == "Tier 1" })]
	if tier.Outcome != cond.Fail || len(tier.Groups) != 3 {
		t.Fatalf("tier trace = %+v", tier)
	}
	for _, group := range tier.Groups {
		if group.Type == cond.Resolution && (group.Outcome != cond.Fail || group.Checks[0].Value != "2160p") {
			t.Fatalf("resolution trace = %+v", group)
		}
		if group.Type == cond.ReleaseGroup && (group.Outcome != cond.Pass || group.Checks[1].Value != "TIDEPOOL") {
			t.Fatalf("group trace = %+v", group)
		}
	}
}

func TestCompileProblemsDisableOnlyTheirFormat(t *testing.T) {
	broken := append(formats(),
		Format{Name: "Broken", Conditions: []cond.Condition{{Name: "bad", Type: cond.ReleaseTitle, Patterns: []string{`(unclosed`}}}},
		Format{Name: "x265", Conditions: []cond.Condition{{Name: "dup", Type: cond.Scene}}},
	)
	index := Compile(broken, Options{})
	problems := index.Problems()
	if index.Len() != 5 || len(problems) != 2 {
		t.Fatalf("len %d, problems %+v", index.Len(), problems)
	}
	if problems[0].Format != "Broken" || !errors.Is(problems[0].Err, cond.ErrPattern) {
		t.Fatalf("problem = %+v", problems[0])
	}
	if problems[1].Format != "x265" || !errors.Is(problems[1].Err, ErrDuplicate) {
		t.Fatalf("problem = %+v", problems[1])
	}
	f := movieFacts(t, "Lantern.Harbor.2021.1080p.BluRay.x264-QUAYSIDE", cond.Facts{})
	if result := index.Evaluate(context.Background(), cond.NewInput(f), false); result.Contains("Broken") {
		t.Fatal("a disabled format matched")
	}
}

func TestPatternsAreSharedAcrossFormats(t *testing.T) {
	cache := dotnetregex.NewCache(16)
	shared := []Format{
		{Name: "A", Conditions: []cond.Condition{{Type: cond.ReleaseGroup, Patterns: []string{`\bQUAYSIDE\b`}}}},
		{Name: "B", Conditions: []cond.Condition{{Type: cond.ReleaseGroup, Patterns: []string{`\bQUAYSIDE\b`}, Negate: true}}},
	}
	index := Compile(shared, Options{Cache: cache})
	if len(index.Patterns()) != 1 || cache.Len() != 1 {
		t.Fatalf("%d patterns, cache %d", len(index.Patterns()), cache.Len())
	}
}

func TestEnrichFields(t *testing.T) {
	index := Compile(formats(), Options{})
	f := movieFacts(t, "Lantern.Harbor.2021.1080p.BluRay.x264-QUAYSIDE", cond.Facts{})
	result := index.Evaluate(context.Background(), cond.NewInput(f), false)
	if got := result.EnrichFields(nil); !slices.Equal(got, []string{"freeleech", "size"}) {
		t.Fatalf("fields = %v", got)
	}
	onlyBig := func(name string) bool { return name == "Big" }
	if got := result.EnrichFields(onlyBig); !slices.Equal(got, []string{"size"}) {
		t.Fatalf("relevant fields = %v", got)
	}
	none := func(string) bool { return false }
	if got := result.EnrichFields(none); got != nil {
		t.Fatalf("irrelevant formats requested %v", got)
	}
}

func TestEvaluateLazily(t *testing.T) {
	index := Compile(formats(), Options{})
	title := "Lantern.Harbor.2021.1080p.BluRay.x264-QUAYSIDE"
	f := movieFacts(t, title, cond.Facts{})
	calls := 0
	enrich := func(ctx context.Context, fields []string) (*cond.Facts, error) {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Fatal("enrichment has no deadline")
		}
		if !slices.Equal(fields, []string{"freeleech", "size"}) {
			t.Fatalf("fields = %v", fields)
		}
		// Acquisition filled the size; the flags stayed unavailable.
		return movieFacts(t, title, cond.Facts{Size: cond.Is(int64(20e9))}), nil
	}
	result, report := index.EvaluateLazily(context.Background(), f, false, nil, enrich, time.Second, nil)
	if calls != 1 || !result.Contains("Big") || len(result.Undetermined) != 1 || len(report.Fields) != 2 {
		t.Fatalf("calls %d, result %+v, report %+v", calls, result, report)
	}

	// No relevant undetermined format: no call.
	calls = 0
	_, report = index.EvaluateLazily(context.Background(), f, false, func(string) bool { return false }, enrich, time.Second, nil)
	if calls != 0 || report.Fields != nil {
		t.Fatalf("enriched without a relevant format: %d, %+v", calls, report)
	}

	// An enrichment error keeps the first result.
	failing := func(context.Context, []string) (*cond.Facts, error) { return nil, errors.New("indexer down") }
	result, report = index.EvaluateLazily(context.Background(), f, false, nil, failing, time.Second, nil)
	if report.Err == nil || result.Contains("Big") || len(result.Undetermined) != 2 {
		t.Fatalf("result %+v, report %+v", result, report)
	}
}

func TestTimeoutIsUndeterminedButNotEnrichable(t *testing.T) {
	index := Compile([]Format{{Name: "Slow", Conditions: []cond.Condition{
		{Type: cond.ReleaseTitle, Patterns: []string{`^(a+)+$`}},
	}}}, Options{Cache: dotnetregex.NewCache(4)})
	timeouts := 0
	f := &cond.Facts{Title: strings.Repeat("a", 5000) + "!"}
	result, report := index.EvaluateLazily(context.Background(), f, false, nil,
		func(context.Context, []string) (*cond.Facts, error) { t.Fatal("enriched a timeout"); return nil, nil },
		time.Second, func() { timeouts++ })
	if len(result.Undetermined) != 1 || result.Undetermined[0].Checks[0].Reason != cond.ReasonPatternTimeout {
		t.Fatalf("result = %+v", result)
	}
	if timeouts != 1 || report.Fields != nil || !index.Patterns()[0].Slow() {
		t.Fatalf("timeouts %d, report %+v", timeouts, report)
	}
}

// TestEnrichmentMetrics checks bonnyread_evaluation_enrich_seconds and
// _deadline_exceeded_total (EVL-044, EVL-105).
func TestEnrichmentMetrics(t *testing.T) {
	index := Compile(formats(), Options{})
	f := movieFacts(t, "Lantern.Harbor.2021.1080p.BluRay.x264-QUAYSIDE", cond.Facts{})
	enriched := seriestest.Value("bonnyread_evaluation_enrich_seconds", map[string]string{})
	exceeded := seriestest.Value("bonnyread_evaluation_deadline_exceeded_total", map[string]string{})
	slow := func(ctx context.Context, _ []string) (*cond.Facts, error) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if _, report := index.EvaluateLazily(context.Background(), f, false, nil, slow, time.Millisecond, nil); report.Err == nil {
		t.Fatal("the slow enrichment did not time out")
	}
	if got := seriestest.Value("bonnyread_evaluation_enrich_seconds", map[string]string{}); got != enriched+1 {
		t.Fatalf("enrich samples = %v, want %v", got, enriched+1)
	}
	if got := seriestest.Value("bonnyread_evaluation_deadline_exceeded_total", map[string]string{}); got != exceeded+1 {
		t.Fatalf("deadline exceeded = %v, want %v", got, exceeded+1)
	}
}
