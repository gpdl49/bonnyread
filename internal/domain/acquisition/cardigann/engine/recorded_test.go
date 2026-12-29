package engine

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Generated independently with git hash-object and git mktree on testdata/recorded.
const recordedTree = "388bf179e18226a6180545ec1e2a3a1c4149c656"

const goldenDefinitions = "testdata/golden/definitions"

func runRecordedInventory(t *testing.T, defs, defsTree, dir, tree string) (report, string) {
	t.Helper()
	set, err := loadRecorded(dir, tree)
	if err != nil {
		t.Fatal(err)
	}
	r, err := inventoryWithOptions(defs, defsTree, true, scanOptions{validate: defs == goldenDefinitions, recorded: set})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	return r, string(data)
}

func TestRecordedFixtures(t *testing.T) {
	r, data := runRecordedInventory(t, goldenDefinitions, goldenTree, "testdata/recorded", recordedTree)
	want := recordedSummary{
		Tree: recordedTree, Definitions: 2, Covered: 2, Passed: 2, Cases: 5, CasesPassed: 5,
		Templates: 11, TemplatesRendered: 11, FailuresByKind: map[string]int{},
	}
	if r.failedFiles() != 0 || r.Recorded == nil || fmt.Sprint(*r.Recorded) != fmt.Sprint(want) {
		t.Fatalf("report %s", data)
	}
	if _, again := runRecordedInventory(t, goldenDefinitions, goldenTree, "testdata/recorded", recordedTree); again != data {
		t.Fatal("nondeterministic report")
	}
	for _, pin := range []string{goldenTree, strings.Repeat("0", 40), "388bf179"} {
		if _, err := loadRecorded("testdata/recorded", pin); err == nil {
			t.Errorf("accepted recorded directory under pin %q", pin)
		}
	}
	if _, err := inventoryWithOptions(goldenDefinitions, goldenTree, true, scanOptions{
		fixtures: &goldenManifest{Tree: goldenTree}, recorded: &recordedSet{files: map[string]*recordedFixture{}},
	}); err == nil {
		t.Fatal("accepted both fixture modes")
	}
}

// copyRecorded copies the committed fixtures to a temporary directory, applies
// change and returns the directory with its Git tree ID.
func copyRecorded(t *testing.T, change func(dir string, fixtures map[string]*recordedFixture)) (string, string) {
	t.Helper()
	dir := t.TempDir()
	fixtures := map[string]*recordedFixture{}
	for _, name := range []string{"lantern.yml", "orchard.yml"} {
		data, err := os.ReadFile(filepath.Join("testdata/recorded", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		fixtures[name] = decodeRecorded(data)
		if fixtures[name] == nil {
			t.Fatalf("%s: invalid committed fixture", name)
		}
	}
	change(dir, fixtures)
	for name, fixture := range fixtures {
		data, err := json.Marshal(fixture)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, name+".json"), data)
	}
	return dir, testTreeID(t, dir)
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// testTreeID computes the Git tree ID of a flat directory of non-executable files.
func testTreeID(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var tree bytes.Buffer
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&tree, "100644 %s%c", entry.Name(), 0)
		tree.Write(objectID("blob", data))
	}
	return hex.EncodeToString(objectID("tree", tree.Bytes()))
}

func TestRecordedFailureReports(t *testing.T) {
	const secret = "private-fixture-value"
	for _, tc := range []struct {
		name        string
		change      func(dir string, fixtures map[string]*recordedFixture)
		file        int // index of the failing file in the report
		failures    []fixtureFailure
		summary     func(*recordedSummary) bool
		failedFiles int
	}{
		{
			name:     "missing fixture",
			change:   func(_ string, f map[string]*recordedFixture) { delete(f, "orchard.yml") },
			file:     1,
			failures: []fixtureFailure{{0, "missing-fixture"}},
			summary: func(s *recordedSummary) bool {
				return s.Missing == 1 && s.Covered == 1 && s.Passed == 1 && s.FailuresByKind["missing-fixture"] == 1
			},
			failedFiles: 1,
		},
		{
			name: "malformed fixture",
			change: func(dir string, f map[string]*recordedFixture) {
				delete(f, "lantern.yml")
				writeFile(t, filepath.Join(dir, "lantern.yml.json"), []byte(`{"Tree":"`+secret+`",`))
			},
			failures:    []fixtureFailure{{0, "fixture-invalid"}},
			summary:     func(s *recordedSummary) bool { return s.Invalid == 1 && s.Covered == 1 },
			failedFiles: 1,
		},
		{
			name: "unknown fixture field",
			change: func(dir string, f map[string]*recordedFixture) {
				delete(f, "lantern.yml")
				writeFile(t, filepath.Join(dir, "lantern.yml.json"), []byte(`{"Cases":[],"`+secret+`":1}`))
			},
			failures:    []fixtureFailure{{0, "fixture-invalid"}},
			summary:     func(s *recordedSummary) bool { return s.Invalid == 1 },
			failedFiles: 1,
		},
		{
			name:        "absent case list",
			change:      func(_ string, f map[string]*recordedFixture) { f["lantern.yml"].Cases = nil },
			failures:    []fixtureFailure{{0, "fixture-invalid"}},
			summary:     func(s *recordedSummary) bool { return s.Invalid == 1 },
			failedFiles: 1,
		},
		{
			name:        "empty case list",
			change:      func(_ string, f map[string]*recordedFixture) { f["lantern.yml"].Cases = []goldenCase{} },
			failures:    []fixtureFailure{{0, "no-cases"}},
			summary:     func(s *recordedSummary) bool { return s.Invalid == 1 && s.FailuresByKind["no-cases"] == 1 },
			failedFiles: 1,
		},
		{
			name: "case limit",
			change: func(_ string, f map[string]*recordedFixture) {
				f["lantern.yml"].Cases = slices.Repeat(f["lantern.yml"].Cases[:1], maxRecordedCases+1)
			},
			failures:    []fixtureFailure{{0, "case-limit"}},
			summary:     func(s *recordedSummary) bool { return s.Invalid == 1 },
			failedFiles: 1,
		},
		{
			name:        "definitions tree pin",
			change:      func(_ string, f map[string]*recordedFixture) { f["lantern.yml"].Tree = syntheticTree },
			failures:    []fixtureFailure{{0, "pin-tree"}},
			summary:     func(s *recordedSummary) bool { return s.Stale == 1 && s.Covered == 1 },
			failedFiles: 1,
		},
		{
			name:        "definition name pin",
			change:      func(_ string, f map[string]*recordedFixture) { f["lantern.yml"].Definition = "orchard.yml" },
			failures:    []fixtureFailure{{0, "pin-definition"}},
			summary:     func(s *recordedSummary) bool { return s.Stale == 1 },
			failedFiles: 1,
		},
		{
			name:        "definition blob pin",
			change:      func(_ string, f map[string]*recordedFixture) { f["orchard.yml"].Blob = strings.Repeat("0", 40) },
			file:        1,
			failures:    []fixtureFailure{{0, "pin-blob"}},
			summary:     func(s *recordedSummary) bool { return s.Stale == 1 && s.FailuresByKind["pin-blob"] == 1 },
			failedFiles: 1,
		},
		{
			name: "release expectation",
			change: func(_ string, f map[string]*recordedFixture) {
				f["lantern.yml"].Cases[0].WantReleases[0].Title = secret
			},
			failures: []fixtureFailure{{1, "releases-mismatch"}},
			summary: func(s *recordedSummary) bool {
				return s.Covered == 2 && s.Passed == 1 && s.Cases == 5 && s.CasesPassed == 4
			},
			failedFiles: 1,
		},
		{
			name: "request expectation",
			change: func(_ string, f map[string]*recordedFixture) {
				f["orchard.yml"].Cases[2].WantInputs["q"] = secret
			},
			file:        1,
			failures:    []fixtureFailure{{3, "inputs-mismatch"}},
			summary:     func(s *recordedSummary) bool { return s.CasesPassed == 4 },
			failedFiles: 1,
		},
		{
			name: "recorded body",
			change: func(_ string, f map[string]*recordedFixture) {
				f["lantern.yml"].Cases[0].Body = json.RawMessage(`{"payload":{"` + secret + `":[]}}`)
			},
			failures:    []fixtureFailure{{1, "rows-missing"}},
			summary:     func(s *recordedSummary) bool { return s.CasesPassed == 4 },
			failedFiles: 1,
		},
		{
			name: "unknown fixture file",
			change: func(dir string, _ map[string]*recordedFixture) {
				writeFile(t, filepath.Join(dir, secret+".yml.json"), []byte(`{}`))
			},
			file: -1,
			summary: func(s *recordedSummary) bool {
				return s.UnknownFixtures == 1 && s.Passed == 2 && s.FailuresByKind["unknown-fixture"] == 1
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, tree := copyRecorded(t, tc.change)
			r, data := runRecordedInventory(t, goldenDefinitions, goldenTree, dir, tree)
			if r.failedFiles() != tc.failedFiles || !tc.summary(r.Recorded) || strings.Contains(data, secret) {
				t.Fatalf("report %s", data)
			}
			if tc.file >= 0 && !slices.Equal(r.Files[tc.file].Fixtures.Failures, tc.failures) {
				t.Fatalf("file report %+v", r.Files[tc.file].Fixtures)
			}
			if _, again := runRecordedInventory(t, goldenDefinitions, goldenTree, dir, tree); again != data {
				t.Fatal("nondeterministic report")
			}
		})
	}
}

func TestRecordedRenderFailure(t *testing.T) {
	data := []byte("links:\n  path: '{{ .DownloadUri.AbsolutePath }}'\n  plain: '{{ .Keywords }}'\n  broken: '{{ nope }}'\n")
	c := goldenCase{}
	c.Values.DownloadURI = "ftp://private-fixture-value/x"
	set := &recordedSet{definitions: goldenTree, files: map[string]*recordedFixture{"x.yml": {
		Tree: goldenTree, Definition: "x.yml", Blob: hex.EncodeToString(objectID("blob", data)),
		Cases: []goldenCase{{}, c},
	}}}
	r, err := scanWithOptions("x.yml", data, scanOptions{recorded: set, render: true})
	if err != nil {
		t.Fatal(err)
	}
	got, _ := json.Marshal(r.Fixtures)
	render := r.Fixtures.Render
	// Each case fails its search-path check, so the render result is independent of extraction.
	if render == nil || render.Templates != 2 || render.Rendered != 1 ||
		!slices.Equal(render.Failures, []recordedRenderFailure{{2, 2, 9, "invalid-download-uri"}}) ||
		!slices.Equal(r.Fixtures.Failures, []fixtureFailure{{1, "missing-expectation"}, {2, "missing-expectation"}}) ||
		strings.Contains(string(got), "private-fixture-value") {
		t.Fatalf("fixture report %s", got)
	}
}

func TestRecordedRejectedDefinition(t *testing.T) {
	defs := t.TempDir()
	lantern, err := os.ReadFile(filepath.Join(goldenDefinitions, "lantern.yml"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(defs, "lantern.yml"), lantern)
	writeFile(t, filepath.Join(defs, "broken.yml"), []byte("private-fixture-value: ["))
	defsTree := testTreeID(t, defs)
	dir, tree := copyRecorded(t, func(_ string, f map[string]*recordedFixture) {
		delete(f, "orchard.yml")
		f["lantern.yml"].Tree = defsTree
	})
	writeFile(t, filepath.Join(dir, "broken.yml.json"), []byte(`{}`))
	tree = testTreeID(t, dir)
	r, data := runRecordedInventory(t, defs, defsTree, dir, tree)
	s := r.Recorded
	if r.failedFiles() != 1 || s.Definitions != 2 || s.Rejected != 1 || s.Covered != 1 || s.Passed != 1 ||
		s.UnknownFixtures != 0 || strings.Contains(data, "private-fixture-value") {
		t.Fatalf("report %s", data)
	}
}
