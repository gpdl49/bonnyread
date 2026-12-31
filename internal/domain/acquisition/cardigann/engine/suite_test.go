package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestSuiteSyntheticTree(t *testing.T) {
	set, err := loadRecorded("testdata/recorded", recordedTree)
	if err != nil {
		t.Fatal(err)
	}
	s, _, err := runSuite(goldenDefinitions, goldenTree, set)
	if err != nil {
		t.Fatal(err)
	}
	if s.Definitions != 2 || s.Recorded.Covered != 2 || s.Recorded.Passed != 2 || s.Tree != goldenTree {
		t.Fatalf("suite %+v", s)
	}
	for _, f := range s.Files {
		if f.Recorded != "pass" || slices.ContainsFunc(f.Failures, func(x string) bool { return strings.HasPrefix(x, "recorded:") }) {
			t.Errorf("%s: %+v", f.File, f)
		}
		// The synthetic definitions have no links, so the runtime cannot
		// build a request for them.
		if !slices.Contains(f.Failures, "request:no-link") && !slices.ContainsFunc(f.Failures, func(x string) bool { return strings.HasPrefix(x, "parse:") }) {
			t.Errorf("%s: expected a parse or request failure, got %v", f.File, f.Failures)
		}
	}
	again, _, err := runSuite(goldenDefinitions, goldenTree, set)
	if err != nil {
		t.Fatal(err)
	}
	a, _ := json.Marshal(s)
	b, _ := json.Marshal(again)
	if !bytes.Equal(a, b) {
		t.Fatal("nondeterministic suite report")
	}
	// Without recorded fixtures, nothing is reported as recorded.
	bare, _, err := runSuite(goldenDefinitions, goldenTree, nil)
	if err != nil || bare.Recorded.Covered != 0 || bare.Stages["recorded"] != 0 {
		t.Fatalf("bare suite %+v %v", bare, err)
	}
}

func TestSuiteStagesRecordedFailure(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(goldenDefinitions, "lantern.yml"))
	if err != nil {
		t.Fatal(err)
	}
	f := fileResult{File: "lantern.yml", Candidates: 3, Compiled: 3,
		Fixtures: &fixtureResult{Cases: 2, Passed: 1, Failures: []fixtureFailure{{2, "releases-mismatch"}},
			Render: &recordedRenderResult{Templates: 3, Rendered: 2, Failures: []recordedRenderFailure{{1, 4, 5, "missing-key"}}}}}
	sf := suiteStages(f, data)
	if sf.Recorded != "fail" || !slices.Contains(sf.Failures, "recorded:releases-mismatch") || !slices.Contains(sf.Failures, "recorded:render-missing-key") {
		t.Fatalf("%+v", sf)
	}
	missing := suiteStages(fileResult{File: "lantern.yml", Fixtures: &fixtureResult{Failures: []fixtureFailure{{0, "missing-fixture"}}}}, data)
	if missing.Recorded != "" || slices.ContainsFunc(missing.Failures, func(x string) bool { return strings.HasPrefix(x, "recorded:") }) {
		t.Fatalf("missing fixture counted as failure: %+v", missing)
	}
	blocked := suiteStages(fileResult{File: "lantern.yml", Blockers: &blockerResult{Blockers: []blocker{{1, 2, "unsupported-selector", "templated"}}}}, data)
	if !slices.Contains(blocked.Failures, "blocker:unsupported-selector:templated") {
		t.Fatalf("%+v", blocked)
	}
}

func TestSuiteRequestStage(t *testing.T) {
	def := []byte(`id: probe
name: Probe
type: public
links:
  - https://probe.invalid/
caps:
  categorymappings:
    - {id: 1, cat: Movies}
  modes:
    search: [q]
    movie-search: [q, imdbid]
search:
  paths:
    - path: '/search/{{ .Keywords }}'
    - path: '/movie/{{ .Query.IMDBID }}'
      categories: [1]
  rows:
    selector: tr
  fields:
    title:
      selector: a
    download:
      selector: a
      attribute: href
`)
	sf := suiteStages(fileResult{File: "probe.yml"}, def)
	if len(sf.Failures) != 0 || sf.Requests == 0 {
		t.Fatalf("%+v", sf)
	}
	broken := bytes.Replace(def, []byte("{{ .Keywords }}"), []byte("{{ .Keywords "), 1)
	if sf = suiteStages(fileResult{File: "probe.yml"}, broken); !slices.Contains(sf.Failures, "parse:invalid-template") {
		t.Fatalf("%+v", sf)
	}
	badURL := bytes.Replace(def, []byte("'/search/{{ .Keywords }}'"), []byte("'%zz/{{ .Keywords }}'"), 1)
	sf = suiteStages(fileResult{File: "probe.yml"}, badURL)
	if !slices.Contains(sf.Failures, "request:search:search-url") || !slices.Contains(sf.Failures, "request:rss:search-url") {
		t.Fatalf("%+v", sf)
	}
	offsite := bytes.Replace(def, []byte("'/search/{{ .Keywords }}'"), []byte("'http://api.probe.invalid/{{ .Keywords }}'"), 1)
	if sf = suiteStages(fileResult{File: "probe.yml"}, offsite); !slices.Contains(sf.Failures, "request:search:search-origin-https") {
		t.Fatalf("%+v", sf)
	}
	nolink := bytes.Replace(def, []byte("https://probe.invalid/"), []byte("ftp://probe.invalid/"), 1)
	if sf = suiteStages(fileResult{File: "probe.yml"}, nolink); !slices.Contains(sf.Failures, "request:no-link") {
		t.Fatalf("%+v", sf)
	}
}

func TestSuiteDiffAndExpected(t *testing.T) {
	s := suiteReport{Tree: goldenTree, Files: []suiteFile{
		{File: "a.yml", Failures: []string{"blocker:x", "request:search:y"}},
		{File: "b.yml"},
	}}
	want := expectedFailures{Tree: goldenTree, Failures: map[string][]string{
		"a.yml": {"blocker:x"}, "b.yml": {"parse:old"}, "gone.yml": {"yaml:z"},
	}}
	added, fixed := suiteDiff(s, want)
	if !slices.Equal(added, []string{"a.yml\trequest:search:y"}) ||
		!slices.Equal(fixed, []string{"b.yml\tparse:old", "gone.yml\tyaml:z"}) {
		t.Fatalf("added %q fixed %q", added, fixed)
	}
	path := filepath.Join(t.TempDir(), "expected.json")
	if err := writeJSON(path, expectedFrom(s, "abc")); err != nil {
		t.Fatal(err)
	}
	back, err := loadExpected(path)
	if err != nil || back.Commit != "abc" || len(back.Failures) != 1 {
		t.Fatalf("%+v %v", back, err)
	}
	if added, fixed := suiteDiff(s, back); len(added)+len(fixed) != 0 {
		t.Fatalf("round trip differs: %q %q", added, fixed)
	}
	if err := os.WriteFile(path, []byte(`{"Tree":"x","Failures":{},"Extra":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := loadExpected(path); err == nil {
		t.Fatal("unknown field accepted")
	}
	var md bytes.Buffer
	suiteMarkdown(&md, s, added, []string{"b.yml\tparse:old"}, true)
	if !strings.Contains(md.String(), "`b.yml` `parse:old`") {
		t.Fatal(md.String())
	}
}

func TestSuiteMainExitStatus(t *testing.T) {
	dir := t.TempDir()
	expected := filepath.Join(dir, "expected.json")
	summary := filepath.Join(dir, "summary.md")
	quiet(t)
	if status := suiteMain(goldenDefinitions, goldenTree, nil, "", "", "", "", ""); status != 1 {
		t.Fatalf("status %d without a baseline for failing definitions", status)
	}
	if status := suiteMain(goldenDefinitions, goldenTree, nil, "", expected, "c", "", ""); status != 0 {
		t.Fatalf("status %d writing a baseline", status)
	}
	if status := suiteMain(goldenDefinitions, goldenTree, nil, expected, "", "", summary, ""); status != 0 {
		t.Fatalf("status %d against the written baseline", status)
	}
	want, err := loadExpected(expected)
	if err != nil {
		t.Fatal(err)
	}
	for name := range want.Failures {
		want.Failures[name] = append(want.Failures[name], "parse:fixed-elsewhere")
	}
	if err := writeJSON(expected, want); err != nil {
		t.Fatal(err)
	}
	if status := suiteMain(goldenDefinitions, goldenTree, nil, expected, "", "", summary, ""); status != 1 {
		t.Fatalf("status %d with a stale baseline entry", status)
	}
	want.Tree = strings.Repeat("0", 40)
	if err := writeJSON(expected, want); err != nil {
		t.Fatal(err)
	}
	if status := suiteMain(goldenDefinitions, goldenTree, nil, expected, "", "", "", ""); status != 1 {
		t.Fatalf("status %d with another tree", status)
	}
	if md, err := os.ReadFile(summary); err != nil || !strings.Contains(string(md), "Cardigann golden suite") {
		t.Fatalf("summary %q %v", md, err)
	}
}

// quiet discards stdout and stderr for the rest of the test.
func quiet(t *testing.T) {
	t.Helper()
	null, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	stdout, stderr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = null, null
	t.Cleanup(func() { os.Stdout, os.Stderr = stdout, stderr; null.Close() })
}

const recordProbe = `id: jsonprobe
name: JSON Probe
type: public
links:
  - https://probe.invalid/
caps:
  categorymappings:
    - {id: 7, cat: Movies}
  modes:
    search: [q]
search:
  paths:
    - path: /api/search
      response:
        type: json
  inputs:
    query: '{{ .Keywords }}'
  rows:
    selector: payload.items
  fields:
    title:
      selector: name
    download:
      selector: link
    category:
      selector: cat
    size:
      selector: bytes
    seeders:
      selector: seeders
`

func TestRecordReplays(t *testing.T) {
	defs := t.TempDir()
	if err := os.WriteFile(filepath.Join(defs, "jsonprobe.yml"), []byte(recordProbe), 0o644); err != nil {
		t.Fatal(err)
	}
	defsTree := testTreeID(t, defs)
	var gotUA, gotPath, gotQuery string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA, gotPath, gotQuery = r.UserAgent(), r.URL.Path, r.URL.Query().Get("query")
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"payload":{"items":[{"name":"debian.iso","link":"/t/1.torrent","cat":"7","bytes":10,"seeders":3,
			"username":"someone"}]}}`))
	}))
	defer server.Close()
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	fixture, err := record(context.Background(), server.Client().Transport, defs, defsTree, "jsonprobe.yml",
		"search", server.URL+"/", []string{"ubuntu"}, 1, now)
	if err != nil {
		t.Fatal(err)
	}
	if gotUA != recordUserAgent || gotPath != "/api/search" || gotQuery != "ubuntu" {
		t.Fatalf("request ua %q path %q query %q", gotUA, gotPath, gotQuery)
	}
	if len(fixture.Cases) != 1 || len(fixture.Cases[0].WantReleases) != 1 || fixture.Tree != defsTree ||
		!slices.Equal(fixture.Cases[0].WantReleases[0].Categories, []int{2000}) {
		t.Fatalf("%+v", fixture)
	}
	if bytes.Contains(fixture.Cases[0].Body, []byte("someone")) || !bytes.Contains(fixture.Cases[0].Body, []byte(`"username":"redacted"`)) {
		t.Fatalf("body not redacted: %s", fixture.Cases[0].Body)
	}
	// The fixture replays in the recorded lane.
	dir := t.TempDir()
	if err := writeJSON(filepath.Join(dir, "jsonprobe.yml.json"), fixture); err != nil {
		t.Fatal(err)
	}
	tree := testTreeID(t, dir)
	set, err := loadRecorded(dir, tree)
	if err != nil {
		t.Fatal(err)
	}
	r, err := inventoryWithOptions(defs, defsTree, true, scanOptions{recorded: set})
	if err != nil {
		t.Fatal(err)
	}
	if r.Recorded.Covered != 1 || r.Recorded.Passed != 1 || r.Recorded.CasesPassed != 1 {
		t.Fatalf("%+v", r.Recorded)
	}

	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusForbidden) })
	if _, err := record(context.Background(), server.Client().Transport, defs, defsTree, "jsonprobe.yml",
		"search", server.URL+"/", []string{"ubuntu"}, 1, now); err == nil || !strings.Contains(err.Error(), "403") {
		t.Fatalf("forbidden response recorded: %v", err)
	}
}

func TestScrubHTML(t *testing.T) {
	page := []byte(`<html><head><meta name="csrf-token" content="s3cret"><meta name="description" content="keep">
<script>var sid="abc"</script><style>.x{}</style></head><body><!-- user 42 -->
<form><input type="hidden" name="token" value="t0ken"><input name="q" value="debian"></form>
<table><tr><td><a href="/t/1">debian.iso</a></td></tr></table><iframe src="/ads"></iframe></body></html>`)
	out, err := scrubHTML(page)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"s3cret", "sid=", "t0ken", "user 42", "iframe", ".x{}"} {
		if bytes.Contains(out, []byte(secret)) {
			t.Errorf("scrubbed page still contains %q: %s", secret, out)
		}
	}
	for _, kept := range []string{`content="keep"`, `value="debian"`, `<a href="/t/1">debian.iso</a>`} {
		if !bytes.Contains(out, []byte(kept)) {
			t.Errorf("scrubbed page lost %q: %s", kept, out)
		}
	}
}
