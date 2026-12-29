package engine

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
)

const goldenTree = "317b6419626247b0e3849cc9c0226247b5c62fee"

func TestGoldenFixture(t *testing.T) {
	manifest, err := loadCases("testdata/golden/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	opt := scanOptions{validate: true, render: true, fixtures: manifest}
	run := func() (report, []byte) {
		t.Helper()
		r, err := inventoryWithOptions("testdata/golden/definitions", goldenTree, true, opt)
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		return r, data
	}
	r, data := run()
	if len(r.Files) != 2 || r.SchemaVersion != 11 || r.failedFiles() != 0 {
		t.Fatalf("report %s", data)
	}
	f := r.Files[0]
	if f.Validation == nil || f.Validation.Warnings != 0 || f.Candidates != 6 || f.Compiled != 6 || f.Render.Rendered != 6 ||
		f.Fixtures.Cases != 2 || f.Fixtures.Passed != 2 {
		t.Fatalf("report %s", data)
	}
	f = r.Files[1]
	if f.Validation == nil || f.Validation.Warnings != 0 || f.File != "orchard.yml" || f.Candidates != 5 || f.Compiled != 5 || f.Render.Rendered != 5 ||
		f.Fixtures.Cases != 3 || f.Fixtures.Passed != 3 ||
		f.FilterRegex == nil || *f.FilterRegex != (filterRegexCounts{Regexp: 1, ReReplace: 2, Compiled: 3, Probed: 3}) {
		t.Fatalf("report %s", data)
	}
	if _, again := run(); !bytes.Equal(data, again) {
		t.Fatal("nondeterministic report")
	}
	for _, tc := range []struct {
		name   string
		change func(*goldenCase)
		kind   string
	}{
		{"incorrect path", func(c *goldenCase) { c.WantPath = new(string) }, "path-mismatch"},
		{"incorrect request", func(c *goldenCase) { c.WantInputs = map[string]string{} }, "inputs-mismatch"},
		{"incorrect release", func(c *goldenCase) { c.WantReleases[0].Title = "private-fixture-value" }, "releases-mismatch"},
		{"missing rows", func(c *goldenCase) { c.Body = json.RawMessage(`{"payload":{}}`) }, "rows-missing"},
		{"missing required field", func(c *goldenCase) { c.Body = json.RawMessage(`{"payload":{"items":[{}]}}`) }, "invalid-field"},
		{"missing expectation", func(c *goldenCase) { c.WantReleases = nil }, "missing-expectation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			opt.fixtures, err = loadCases("testdata/golden/cases.json")
			if err != nil {
				t.Fatal(err)
			}
			tc.change(&opt.fixtures.Definitions["lantern.yml"][0])
			r, data := run()
			f := r.Files[0].Fixtures
			if r.failedFiles() != 1 || f.Passed != 1 || len(f.Failures) != 1 ||
				f.Failures[0] != (fixtureFailure{1, tc.kind}) ||
				strings.Contains(string(data), "private-fixture-value") {
				t.Fatalf("report %s", data)
			}
		})
	}
}

func TestGoldenReleaseOrder(t *testing.T) {
	manifest, err := loadCases("testdata/golden/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	want := manifest.Definitions["orchard.yml"][0].WantReleases
	want[0], want[1] = want[1], want[0]
	r, err := inventoryWithOptions("testdata/golden/definitions", goldenTree, true, scanOptions{render: true, fixtures: manifest})
	if err != nil || r.failedFiles() != 1 {
		t.Fatalf("report %+v, error %v", r, err)
	}
	orchard := r.Files[1].Fixtures
	if orchard.Passed != 2 || len(orchard.Failures) != 1 || orchard.Failures[0] != (fixtureFailure{1, "releases-mismatch"}) {
		t.Fatalf("fixture report %+v", orchard)
	}
}

func TestGoldenMissingFixtureAndMismatchedTree(t *testing.T) {
	manifest := &goldenManifest{Tree: syntheticTree, Definitions: map[string][]goldenCase{}}
	r, err := inventoryWithOptions("testdata/synthetic", syntheticTree, true, scanOptions{render: true, fixtures: manifest})
	if err != nil || r.failedFiles() != 2 || len(r.Files) != 2 {
		t.Fatalf("report %+v, error %v", r, err)
	}
	for _, f := range r.Files {
		if len(f.Fixtures.Failures) != 1 || f.Fixtures.Failures[0].Kind != "missing-fixture" {
			t.Fatalf("file report %+v", f)
		}
	}
	manifest.Tree = goldenTree
	if _, err := inventoryWithOptions("testdata/synthetic", syntheticTree, true, scanOptions{render: true, fixtures: manifest}); err == nil {
		t.Fatal("accepted fixture manifest pinned to a different definition tree")
	}
	manifest.Tree = syntheticTree
	manifest.Definitions["absent.yml"] = []goldenCase{{}}
	if _, err := inventoryWithOptions("testdata/synthetic", syntheticTree, true, scanOptions{render: true, fixtures: manifest}); err == nil {
		t.Fatal("accepted a fixture case for a definition outside the verified tree")
	}
}

func TestRenderFailureLocation(t *testing.T) {
	r, err := scanWithOptions("example.yml", []byte("broken: '{{nope private-value}}'\n"), scanOptions{render: true})
	if err != nil || len(r.Render.Failures) != 1 ||
		r.Render.Failures[0] != (templateFailure{1, 9, "compile", "unsupported"}) {
		t.Fatalf("report %+v, error %v", r, err)
	}
}

func TestRenderBudgetFailure(t *testing.T) {
	const blocks = "{{if .Keywords}}x{{end}}"
	source := "value: '" + strings.Repeat(blocks, cardigann.MaxEvaluatedConditions+1) + "'"
	r, err := scanWithOptions("example.yml", []byte(source), scanOptions{render: true})
	if err != nil || r.Compiled != 1 || r.Render.Rendered != 0 || len(r.Render.Failures) != 1 ||
		r.Render.Failures[0] != (templateFailure{1, 8, "render-empty", "limit"}) {
		t.Fatalf("report %+v, error %v", r, err)
	}
}
