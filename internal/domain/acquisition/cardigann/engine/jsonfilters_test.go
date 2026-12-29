package engine

import (
	"testing"
)

// Generated independently with git hash-object and git mktree --missing on
// testdata/jsonfilters/definitions.
const jsonFiltersTree = "247c6920efc2709f824630dc8ab9a306799e4580"

// The jsonfilters lane covers JSON index and pseudo selectors, a templated
// rows selector, templated re_replace and prepend, and the string filters.
func TestJSONFilterFixtures(t *testing.T) {
	manifest, err := loadCases("testdata/jsonfilters/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	r, err := inventoryWithOptions("testdata/jsonfilters/definitions", jsonFiltersTree, true,
		scanOptions{validate: true, render: true, fixtures: manifest, blockers: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Files) != 1 || r.failedFiles() != 0 {
		t.Fatalf("report %+v", r)
	}
	f := r.Files[0]
	if f.Validation == nil || f.Validation.Errors+f.Validation.Warnings != 0 || f.Fixtures.Cases != 2 || f.Fixtures.Passed != 2 || !f.Blockers.Ready {
		t.Fatalf("validation %+v fixtures %+v blockers %+v", f.Validation, f.Fixtures, f.Blockers)
	}
}
