package engine

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann"
	"go.yaml.in/yaml/v4"
)

// The recorded fixture directory is supplied separately from the source tree
// and verified as its own Git tree. It holds one <definition>.json file for
// each covered definition. Files without the .json extension, such as a
// provenance note, are hashed into the tree and otherwise ignored.
var recordedLimits = treeLimits{files: maxFiles, fileBytes: 8 << 20, treeBytes: 128 << 20}

const maxRecordedCases = 64

// recordedFixture pins one definition's recorded response cases to the
// verified definitions tree and to the Git blob ID of the definition file.
type recordedFixture struct {
	Tree       string
	Definition string
	Blob       string
	Cases      []goldenCase
}

type recordedSet struct {
	tree string
	// files maps a definition filename to its decoded fixture, or to nil when
	// the fixture file is present but invalid.
	files       map[string]*recordedFixture
	unknown     int
	definitions string // verified definitions tree ID
}

// recordedSummary counts definitions by recorded-fixture outcome. It holds only
// counts and fixed failure codes, never fixture names, URLs, values or bodies.
type recordedSummary struct {
	Tree                         string
	Definitions                  int // YAML files in the verified definitions tree
	Covered                      int // definitions whose pinned cases ran
	Passed                       int // covered, every case passed and every brace candidate compiled and rendered
	Missing                      int // definitions without a fixture file
	Invalid                      int // fixture file malformed, with no cases or over the case limit
	Stale                        int // fixture pinned to another tree, filename or definition blob
	Rejected                     int // definitions that failed YAML decoding
	UnknownFixtures              int // .json fixture files naming no YAML definition in the tree
	Cases, CasesPassed           int
	Templates, TemplatesRendered int
	FailuresByKind               map[string]int
}

type recordedRenderResult struct {
	// Templates counts compiled brace candidates; Rendered counts those that
	// executed without error against the values of every recorded case.
	Templates, Rendered int
	Failures            []recordedRenderFailure `json:",omitempty"`
}

type recordedRenderFailure struct {
	Case, Line, Column int
	Kind               string
}

func loadRecorded(dir, expected string) (*recordedSet, error) {
	files, id, err := readVerifiedTree(dir, expected, recordedLimits)
	if err != nil {
		return nil, err
	}
	set := &recordedSet{tree: hex.EncodeToString(id), files: map[string]*recordedFixture{}}
	for _, f := range files {
		name, ok := strings.CutSuffix(f.name, ".json")
		if !ok {
			continue
		}
		set.files[name] = decodeRecorded(f.data)
	}
	return set, nil
}

// decodeRecorded returns nil for any malformed fixture so that decoder
// messages, which can quote fixture content, never reach the report.
func decodeRecorded(data []byte) *recordedFixture {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var fixture recordedFixture
	if dec.Decode(&fixture) != nil || dec.Decode(new(any)) != io.EOF || fixture.Cases == nil {
		return nil
	}
	return &fixture
}

// bind records the verified definitions tree and counts fixture files that
// name no YAML definition in it.
func (s *recordedSet) bind(tree string, definitions []treeFile) {
	s.definitions, s.unknown = tree, 0
	for name := range s.files {
		if !slices.ContainsFunc(definitions, func(f treeFile) bool { return f.name == name }) {
			s.unknown++
		}
	}
}

// runRecorded checks pins and runs the recorded cases for one decoded
// definition. It returns the cases to render when the pins hold.
func runRecorded(root *yaml.Node, name string, data []byte, set *recordedSet) (*fixtureResult, []goldenCase) {
	fixture, present := set.files[name]
	switch {
	case !present:
		return &fixtureResult{Failures: []fixtureFailure{{Kind: "missing-fixture"}}}, nil
	case fixture == nil:
		return &fixtureResult{Failures: []fixtureFailure{{Kind: "fixture-invalid"}}}, nil
	case fixture.Tree != set.definitions:
		return &fixtureResult{Failures: []fixtureFailure{{Kind: "pin-tree"}}}, nil
	case fixture.Definition != name:
		return &fixtureResult{Failures: []fixtureFailure{{Kind: "pin-definition"}}}, nil
	case fixture.Blob != hex.EncodeToString(objectID("blob", data)):
		return &fixtureResult{Failures: []fixtureFailure{{Kind: "pin-blob"}}}, nil
	case len(fixture.Cases) == 0:
		return &fixtureResult{Failures: []fixtureFailure{{Kind: "no-cases"}}}, nil
	case len(fixture.Cases) > maxRecordedCases:
		return &fixtureResult{Failures: []fixtureFailure{{Kind: "case-limit"}}}, nil
	}
	return runCases(root, withRuntime(name, data, fixture.Cases)), fixture.Cases
}

// withRuntime gives recorded cases the definition's category maps and public
// magnet rule, as Definition.Releases does at runtime, so a recorded case
// asserts the Releases the live engine would return. The synthetic golden
// lanes run without them. A definition the runtime parser rejects keeps the
// cases unchanged; the suite reports the parse failure separately.
func withRuntime(name string, data []byte, cases []goldenCase) []goldenCase {
	def, err := Parse(name, data)
	if err != nil {
		return cases
	}
	out := slices.Clone(cases)
	for i := range out {
		out[i].categories, out[i].categoryDescs, out[i].publicMagnets = def.siteCategories, def.categoryDescs, def.public
	}
	return out
}

type recordedTemplate struct {
	line, column int
	tmpl         cardigann.Template
}

// renderRecorded executes every compiled template with the values of each
// recorded case. It asserts execution only; expected output is asserted for
// the request path, inputs and Releases by the case checks.
func renderRecorded(templates []recordedTemplate, cases []goldenCase) *recordedRenderResult {
	r := &recordedRenderResult{Templates: len(templates)}
templates:
	for _, t := range templates {
		for i, c := range cases {
			values := c.Values
			// Copy maps so no render can observe another case's bindings.
			values.Query, values.Config, values.Result = maps.Clone(c.Values.Query), maps.Clone(c.Values.Config), maps.Clone(c.Values.Result)
			if _, err := t.tmpl.Render(values); err != nil {
				r.Failures = append(r.Failures, recordedRenderFailure{i + 1, t.line, t.column, templateError(err)})
				continue templates
			}
		}
		r.Rendered++
	}
	return r
}

func summarizeRecorded(r *report, set *recordedSet, definitions int) {
	s := &recordedSummary{
		Tree: set.tree, Definitions: definitions, Rejected: len(r.RejectedYAML),
		UnknownFixtures: set.unknown, FailuresByKind: map[string]int{},
	}
	for _, f := range r.Files {
		x := f.Fixtures
		if x == nil {
			continue
		}
		s.Cases += x.Cases
		s.CasesPassed += x.Passed
		for _, failure := range x.Failures {
			s.FailuresByKind[failure.Kind]++
		}
		if x.Render != nil {
			s.Templates += x.Render.Templates
			s.TemplatesRendered += x.Render.Rendered
			for _, failure := range x.Render.Failures {
				s.FailuresByKind["render-"+failure.Kind]++
			}
		}
		switch {
		case x.Render == nil && len(x.Failures) == 1 && x.Failures[0].Kind == "missing-fixture":
			s.Missing++
		case x.Render == nil && len(x.Failures) == 1 && strings.HasPrefix(x.Failures[0].Kind, "pin-"):
			s.Stale++
		case x.Render == nil:
			s.Invalid++ // malformed, empty or oversized case list
		case x.Render != nil:
			s.Covered++
			if len(x.Failures) == 0 && len(x.Render.Failures) == 0 && f.Candidates == f.Compiled {
				s.Passed++
			}
		}
	}
	if s.UnknownFixtures > 0 {
		s.FailuresByKind["unknown-fixture"] = s.UnknownFixtures
	}
	r.Recorded = s
}
