package releaseparser

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"time"
)

// ParseFunc projects a candidate's parse into the corpus axes. Unsupported axes
// are omitted. Each call receives only parser inputs, never golden expectations.
type ParseFunc func(title string, hints Hints) (Facts, error)

type Result string

const (
	Match              Result = "match"
	ExpectedMismatch   Result = "expected_difference"
	UnexpectedMatch    Result = "stale_expected_difference"
	Mismatch           Result = "mismatch"
	Unsupported        Result = "unsupported"
	InvalidObservation Result = "invalid_observation"
	ParseError         Result = "parse_error"
)

// Counts keeps strict agreement separate from reviewed expected differences.
type Counts struct {
	Total               int
	Matching            int
	ExpectedDifferences int
}

func (counts *Counts) add(result Result) {
	counts.Total++
	switch result {
	case Match, UnexpectedMatch:
		counts.Matching++
	case ExpectedMismatch:
		counts.ExpectedDifferences++
	}
}

type Finding struct {
	CaseID string
	Axis   string
	Result Result
	Want   string
	Got    string
	Detail string
}

type Report struct {
	CorpusID    string
	Kind        string
	Cases       int
	ParseErrors int
	Structure   Counts
	Combined    Counts
	Attributes  map[string]Counts
	P50         time.Duration
	P99         time.Duration
	Findings    []Finding
}

// Conforms reports whether every assertion matches or has an exact, still
// applicable expected difference. Parser errors and stale differences fail.
func (report Report) Conforms() bool {
	for _, finding := range report.Findings {
		if finding.Result != ExpectedMismatch {
			return false
		}
	}
	return report.Cases > 0
}

// Evaluate runs a validated corpus. Latency samples include only calls to parse,
// one per fixture in corpus order, and include calls that return errors.
func Evaluate(corpus Corpus, parse ParseFunc) Report {
	report := Report{
		CorpusID: corpus.ID, Kind: corpus.Kind, Cases: len(corpus.Cases),
		Attributes: make(map[string]Counts),
	}
	latencies := make([]time.Duration, 0, len(corpus.Cases))
	for _, fixture := range corpus.Cases {
		hints := fixture.Hints
		hints.KindHints = slices.Clone(hints.KindHints)
		start := time.Now()
		actual, err := parse(fixture.Title, hints)
		latencies = append(latencies, time.Since(start))
		if err != nil {
			report.ParseErrors++
			report.Findings = append(report.Findings, Finding{
				CaseID: fixture.ID, Result: ParseError, Detail: err.Error(),
			})
		}

		var combined agreement
		if len(fixture.Structure) > 0 {
			var structure agreement
			for _, axis := range orderedKeys(fixture.Structure) {
				structure.add(report.compare(fixture, "structure", axis, fixture.Structure, actual.Structure, err))
			}
			result := structure.result()
			report.Structure.add(result)
			combined.add(result)
		}
		for _, axis := range orderedKeys(fixture.Attributes) {
			result := report.compare(fixture, "attributes", axis, fixture.Attributes, actual.Attributes, err)
			counts := report.Attributes[axis]
			counts.add(result)
			report.Attributes[axis] = counts
			combined.add(result)
		}
		report.Combined.add(combined.result())
	}

	if len(latencies) > 0 {
		slices.Sort(latencies)
		report.P50 = nearestRank(latencies, 50)
		report.P99 = nearestRank(latencies, 99)
	}
	return report
}

type agreement struct {
	mismatch           bool
	expectedDifference bool
}

func (value *agreement) add(result Result) {
	switch result {
	case Match, UnexpectedMatch:
	case ExpectedMismatch:
		value.expectedDifference = true
	default:
		value.mismatch = true
	}
}

func (value agreement) result() Result {
	switch {
	case value.mismatch:
		return Mismatch
	case value.expectedDifference:
		return ExpectedMismatch
	default:
		return Match
	}
}

func (report *Report) compare(fixture Case, section, axis string, expected, actual Axes, parseErr error) Result {
	key := section + "." + axis
	want, _ := axisValue(report.Kind, section, axis, expected[axis])
	finding := Finding{CaseID: fixture.ID, Axis: key, Want: string(want)}
	if parseErr != nil {
		return ParseError
	}
	if raw, present := actual[observedAxis(axis)]; present {
		got, err := axisValue(report.Kind, section, observedAxis(axis), raw)
		finding.Got = string(raw)
		difference, hasDifference := fixture.ExpectedDifferences[key]
		switch {
		case err != nil:
			finding.Result = InvalidObservation
			finding.Detail = err.Error()
		case agrees(axis, want, got):
			if !hasDifference {
				return Match
			}
			finding.Result = UnexpectedMatch
			finding.Detail = difference.Issue
		default:
			finding.Result = Mismatch
			if hasDifference {
				allowed, _ := axisValue(report.Kind, section, observedAxis(axis), difference.Actual)
				if bytes.Equal(allowed, maskRevision(axis, allowed, got)) {
					finding.Result = ExpectedMismatch
					finding.Detail = fmt.Sprintf("%s (%s)", difference.Reason, difference.Issue)
				}
			}
		}
	} else {
		finding.Result = Unsupported
	}
	report.Findings = append(report.Findings, finding)
	return finding.Result
}

// agrees reports whether an observation satisfies an assertion. Both values are
// canonical axisValue output. A partial revision compares only the fields it
// names, and language_contains requires every listed language among the
// observed languages. Every other axis compares exactly.
func agrees(axis string, want, got []byte) bool {
	if axis != containsAxis {
		return bytes.Equal(want, maskRevision(axis, want, got))
	}
	var expected, observed []string
	if json.Unmarshal(want, &expected) != nil || json.Unmarshal(got, &observed) != nil || len(expected) == 0 {
		return false
	}
	for _, language := range expected {
		if !slices.Contains(observed, language) {
			return false
		}
	}
	return true
}

// maskRevision keeps only the revision fields that want asserts, so a partial
// revision compares exactly on the fields it names. Both values are canonical
// axisValue output. Other axes, and a null on either side, compare unchanged.
func maskRevision(axis string, want, got []byte) []byte {
	if axis != "revision" {
		return got
	}
	var expected, observed revision
	if json.Unmarshal(want, &expected) != nil || json.Unmarshal(got, &observed) != nil ||
		bytes.Equal(want, []byte("null")) || bytes.Equal(got, []byte("null")) {
		return got
	}
	if expected.Real == nil {
		observed.Real = nil
	}
	if expected.Version == nil {
		observed.Version = nil
	}
	if expected.IsRepack == nil {
		observed.IsRepack = nil
	}
	masked, err := json.Marshal(observed)
	if err != nil {
		return got
	}
	return masked
}

func orderedKeys(axes Axes) []string {
	keys := make([]string, 0, len(axes))
	for key := range axes {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func nearestRank(sorted []time.Duration, percentile int) time.Duration {
	return sorted[(len(sorted)*percentile+99)/100-1]
}
