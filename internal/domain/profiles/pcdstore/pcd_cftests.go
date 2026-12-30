package pcdstore

import (
	"context"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cftest"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/profiles/merge"
)

// PcdCustomFormatTests returns a custom format entity's tests for one score
// domain from its effective doc, sorted by title (PRF-090: titles default to
// the format's own tests).
func PcdCustomFormatTests(effective map[string]merge.Value, domain string) []cftest.Case {
	e := &pcdEffective{effective: effective}
	return e.tests(domain)
}

func (e *pcdEffective) tests(domain string) []cftest.Case {
	var cases []cftest.Case
	for _, key := range e.keyed("tests") {
		cut := strings.LastIndex(key, "|")
		if cut < 0 || key[cut+1:] != domain {
			continue
		}
		raw, _ := e.get("tests[" + key + "]")
		doc, _ := raw.(map[string]any)
		should, ok := doc["should_match"].(bool)
		if !ok {
			continue
		}
		description, _ := doc["description"].(string)
		cases = append(cases, cftest.Case{Title: key[:cut], ShouldMatch: &should, Description: description})
	}
	return cases
}

// checkFormatTests runs a custom format's built-in tests through the shared
// engine (PRF-095). A failing test is recorded as an entity problem and
// never blocks the pull: where a Dictionarry test disagrees with the ported
// Sonarr/Radarr parser tests about attribute detection, the parser is
// authoritative.
func (e *pcdEffective) checkFormatTests(ctx context.Context, parse func(domain, title string) (cond.Facts, error), conditions []pcdCondition) {
	if parse == nil {
		return
	}
	for _, domain := range cftest.Domains {
		cases := e.tests(domain)
		if len(cases) == 0 {
			continue
		}
		var list []cond.Condition
		for _, c := range conditions {
			if c.domain == "*" || c.domain == domain {
				list = append(list, cond.Condition{Name: c.name, Type: cond.Type(c.typ), Negate: c.negate, Required: c.required,
					Patterns: c.payload.Patterns, Values: c.payload.Values, Except: c.payload.Except, Min: c.payload.Min, Max: c.payload.Max})
			}
		}
		set, err := cond.Compile(list, nil)
		if err != nil {
			continue // an unusable condition is reported on its own
		}
		results, err := cftest.Run(ctx, parse, set, domain, cases)
		if err != nil {
			continue
		}
		for _, r := range results {
			if r.Passed == nil || *r.Passed {
				continue
			}
			path := merge.Path{Field: "tests", Key: r.Title, Domain: merge.Domain(domain)}.String()
			want := "match"
			if !*r.ShouldMatch {
				want = "not match"
			}
			e.problem("cf_test_failed", path, "the test expects the format to %s this title, but the shared engine (outcome %s) disagrees; "+
				"the parser tests are authoritative for attribute detection, so this does not block the pull", want, r.Outcome)
		}
	}
}
