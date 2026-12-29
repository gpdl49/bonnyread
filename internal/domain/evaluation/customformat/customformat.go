// Package customformat compiles custom formats, named condition sets, into
// an index and evaluates releases against it (EVL-039, EVL-046 to EVL-050).
// The result is the CF match set that Facts carry (EVL-028) and that every
// slot's score reads (EVL-053).
package customformat

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
	"github.com/gpdl49/bonnyread/internal/platform/metrics/series"
)

// Format is a named set of conditions.
type Format struct {
	Name       string
	Conditions []cond.Condition
}

// Problem records a format that failed to compile. The format is disabled
// and never matches; the owner raises a health issue (EVL-048, PRF-101).
type Problem struct {
	Format string
	Err    error
}

// Options configure compilation.
type Options struct {
	// Cache compiles patterns; nil uses the shared node cache, which
	// de-duplicates patterns by normalised text across formats (EVL-046).
	Cache *dotnetregex.Cache
}

type compiled struct {
	name string
	set  *cond.Set
}

// Index is the compiled form of one profile-store generation's formats for
// one kind. It is immutable and safe for concurrent use. Callers compile
// only reachable formats for the hot path (EVL-049).
type Index struct {
	formats  []compiled // sorted by name
	problems []Problem
}

// ErrDuplicate reports two formats with the same name.
var ErrDuplicate = errors.New("duplicate custom format name")

// Compile builds an index. A format with any invalid condition is left out
// and reported as a Problem; compilation of the others continues.
func Compile(formats []Format, opts Options) *Index {
	index := &Index{}
	seen := make(map[string]bool, len(formats))
	for _, format := range formats {
		if seen[format.Name] {
			index.problems = append(index.problems, Problem{Format: format.Name, Err: ErrDuplicate})
			continue
		}
		seen[format.Name] = true
		set, err := cond.Compile(format.Conditions, opts.Cache)
		if err != nil {
			index.problems = append(index.problems, Problem{Format: format.Name, Err: err})
			continue
		}
		index.formats = append(index.formats, compiled{name: format.Name, set: set})
	}
	slices.SortFunc(index.formats, func(a, b compiled) int { return cmp.Compare(a.name, b.name) })
	return index
}

// Len returns the number of enabled formats.
func (ix *Index) Len() int { return len(ix.formats) }

// Problems lists the disabled formats.
func (ix *Index) Problems() []Problem { return slices.Clone(ix.problems) }

// Patterns returns the compiled patterns of the enabled formats, once each.
func (ix *Index) Patterns() []*dotnetregex.Regex {
	seen := make(map[*dotnetregex.Regex]bool)
	var patterns []*dotnetregex.Regex
	for _, format := range ix.formats {
		for _, pattern := range format.set.Patterns() {
			if !seen[pattern] {
				seen[pattern] = true
				patterns = append(patterns, pattern)
			}
		}
	}
	return patterns
}

// Undetermined is a format that does not match now but could once its
// unknown checks resolve.
type Undetermined struct {
	Format string
	Checks []cond.Check
}

// Trace explains one format in explain mode.
type Trace struct {
	Format  string
	Outcome cond.Outcome
	Groups  []cond.Group
}

// Result is the CF match set of one release.
type Result struct {
	// Matched lists the matching formats, sorted by name (EVL-039).
	Matched []string
	// Undetermined lists formats whose match depends on unknown facts, a
	// timed-out pattern or the evaluation deadline, sorted by name.
	Undetermined []Undetermined
	// Traces holds every format's trace in explain mode, sorted by name.
	Traces []Trace
}

// Contains reports whether a format matched.
func (r Result) Contains(name string) bool {
	_, found := slices.BinarySearch(r.Matched, name)
	return found
}

// Evaluate computes the CF match set for one release's input. Outside
// explain mode each format short-circuits on its first failed required
// condition (EVL-050).
func (ix *Index) Evaluate(ctx context.Context, in *cond.Input, explain bool) Result {
	var result Result
	for _, format := range ix.formats {
		outcome := format.set.Evaluate(ctx, in, explain)
		switch outcome.Outcome {
		case cond.Pass:
			result.Matched = append(result.Matched, format.name)
		case cond.Unknown:
			result.Undetermined = append(result.Undetermined, Undetermined{Format: format.name, Checks: outcome.Unknown})
		}
		if explain {
			result.Traces = append(result.Traces, Trace{Format: format.name, Outcome: outcome.Outcome, Groups: outcome.Groups})
		}
	}
	return result
}

// Score is a slot's CF score: the dot product of the match set with the
// slot's score vector (EVL-053). Formats without a score count zero.
func Score(result Result, scores map[string]int) int {
	total := 0
	for _, name := range result.Matched {
		total += scores[name]
	}
	return total
}

// EnrichFields returns the acquisition Enrich fields (ACQ-146) that could
// change the result: the union, over undetermined formats for which
// relevant returns true, of the enrichable facts their unknown checks read.
// relevant lets the caller drop formats whose flip cannot change any
// target's verdict (EVL-043); nil treats every format as relevant. A
// format that is undetermined only because of a timeout, the deadline or a
// fact enrichment cannot fill contributes nothing.
func (r Result) EnrichFields(relevant func(format string) bool) []string {
	var fields []string
	for _, undetermined := range r.Undetermined {
		if relevant != nil && !relevant(undetermined.Format) {
			continue
		}
		for _, check := range undetermined.Checks {
			if check.Reason != cond.ReasonFactUnknown {
				continue
			}
			if field := check.Fact.EnrichField(); field != "" && !slices.Contains(fields, field) {
				fields = append(fields, field)
			}
		}
	}
	slices.Sort(fields)
	return fields
}

// Enricher fills the requested fields of a release and returns its
// rebuilt facts. Fields it could not fill by the deadline stay Unknown
// (EVL-044). Evaluation wraps acquisition's Enrich (ACQ-146) with it.
type Enricher func(ctx context.Context, fields []string) (*cond.Facts, error)

// Enrichment reports one lazy-enrichment round.
type Enrichment struct {
	Fields   []string      // requested fields; empty when none was needed
	Duration time.Duration // enrichment latency, reported apart from evaluation (EVL-044)
	Err      error
}

// EvaluateLazily evaluates, and when an undetermined relevant format reads
// an enrichable fact, calls enrich once with the union of those fields
// under timeout and evaluates the enriched facts again (EVL-043, EVL-044).
// On an enrichment error the first result stands. It never calls enrich
// when no relevant format could change.
func (ix *Index) EvaluateLazily(ctx context.Context, facts *cond.Facts, explain bool,
	relevant func(format string) bool, enrich Enricher, timeout time.Duration,
	onTimeout func()) (Result, Enrichment) {
	in := cond.NewInput(facts)
	in.OnPatternTimeout = onTimeout
	result := ix.Evaluate(ctx, in, explain)
	fields := result.EnrichFields(relevant)
	if len(fields) == 0 || enrich == nil {
		return result, Enrichment{}
	}
	enrichCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	started := time.Now()
	enriched, err := enrich(enrichCtx, fields)
	report := Enrichment{Fields: fields, Duration: time.Since(started), Err: err}
	series.EvaluationEnrichment(report.Duration, errors.Is(err, context.DeadlineExceeded) || errors.Is(enrichCtx.Err(), context.DeadlineExceeded))
	if err != nil || enriched == nil {
		return result, report
	}
	in = cond.NewInput(enriched)
	in.OnPatternTimeout = onTimeout
	return ix.Evaluate(ctx, in, explain), report
}
