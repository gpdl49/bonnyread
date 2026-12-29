// Package cftest runs custom-format tests (07-profiles.md PRF-090,
// PRF-095): each title is parsed with the in-process parser for the score
// domain's kind (D8) and evaluated with the shared condition engine
// (PRF-089), so the testing API, the UI and the materialiser's built-in test
// check all agree with evaluation.
package cftest

import (
	"context"
	"errors"
	"fmt"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
)

// ErrDomain reports a score domain without an in-process parser yet.
var ErrDomain = errors.New("no in-process parser for this score domain")

// Domains lists the score domains tests can run in.
var Domains = []string{"movie", "tv"}

// Case is one test title. ShouldMatch is nil for an ad-hoc title with no
// expectation.
type Case struct {
	Title       string
	ShouldMatch *bool
	Description string
}

// Result is one test's outcome.
type Result struct {
	Case
	// Outcome is the format's three-valued result. Unknown (a fact the
	// title does not carry, or a pattern timeout) counts as no match, as in
	// evaluation (EVL-042).
	Outcome cond.Outcome
	// Passed compares the match with ShouldMatch; nil without one.
	Passed *bool
	// ParseError is set when the parser rejected the title. The format is
	// still evaluated with the facts that remain known (the title itself).
	ParseError string
	// Groups is the full per-condition trace.
	Groups []cond.Group
}

// Matched reports whether the format matched.
func (r Result) Matched() bool { return r.Outcome == cond.Pass }

// Facts parses a title for a score domain.
func Facts(engine releaseparser.Engine, domain, title string) (cond.Facts, error) {
	switch domain {
	case "movie":
		return facts.Movie(engine, title, cond.Facts{}, facts.Item{})
	case "tv":
		return facts.TV(engine, title, cond.Facts{}, facts.Item{})
	}
	return cond.Facts{Title: title}, fmt.Errorf("%w: %q", ErrDomain, domain)
}

// Run evaluates set against every case in explain mode.
func Run(ctx context.Context, parse func(domain, title string) (cond.Facts, error), set *cond.Set, domain string, cases []Case) ([]Result, error) {
	if _, err := parse(domain, ""); errors.Is(err, ErrDomain) {
		return nil, err
	}
	results := make([]Result, 0, len(cases))
	for _, c := range cases {
		result := Result{Case: c}
		f, err := parse(domain, c.Title)
		if err != nil {
			result.ParseError = err.Error()
		}
		outcome := set.Evaluate(ctx, cond.NewInput(&f), true)
		result.Outcome, result.Groups = outcome.Outcome, outcome.Groups
		if c.ShouldMatch != nil {
			passed := result.Matched() == *c.ShouldMatch
			result.Passed = &passed
		}
		results = append(results, result)
	}
	return results, nil
}
