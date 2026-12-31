package engine

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"
)

// The golden suite (ACQ-035, RDM-007 E1.2) runs every stage the offline
// engine supports over each definition of a verified tree and reduces the
// result to a per-definition list of "stage:code" failures. CI compares that
// list with a committed expected-failures file, so a new failure fails the
// build and a fixed one must be removed from the file.
//
// Stages, in order:
//
//	yaml     the document decodes as one YAML document (load)
//	schema   v11 schema and standalone filter regex validation (parse)
//	compile  every brace candidate compiles (parse)
//	render   every compiled candidate executes in the synthetic contexts
//	parse    the runtime parser accepts the definition (engine.Parse)
//	request  the runtime builds search requests for the standard queries,
//	         under the site and extra search origin policy (D44)
//	blocker  static constructs the recorded extractor cannot run
//	recorded recorded response fixtures, when a fixture exists
//	synthetic offline response checks for specific pinned definitions
//
// A definition without a recorded fixture is counted as uncovered, not as a
// failure, so the recorded lane can grow one definition at a time.

// suiteNow is the fixed clock for request building, so reports are
// deterministic.
var suiteNow = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// suiteQuery is one standard query. Mode names a caps mode the definition
// must advertise for the query to run; empty runs it for every definition.
type suiteQuery struct {
	Label, Mode string
	Query       url.Values
}

var suiteQueries = []suiteQuery{
	{"search", "", url.Values{"t": {"search"}, "q": {"bonnyread test"}}},
	{"rss", "", url.Values{"t": {"search"}}},
	{"tv", "tv", url.Values{"t": {"tvsearch"}, "q": {"bonnyread"}, "season": {"1"}, "ep": {"2"}, "tvdbid": {"12345"}, "imdbid": {"tt0000001"}}},
	{"movie", "movie", url.Values{"t": {"movie"}, "q": {"bonnyread"}, "imdbid": {"tt0000001"}, "tmdbid": {"603"}, "year": {"1999"}}},
}

type suiteReport struct {
	Tree        string
	Definitions int
	// Clean counts definitions with no failure in any stage.
	Clean int
	// Recorded counts definitions with a recorded fixture (Covered) and those
	// whose fixture passed every case and rendered every template (Passed).
	Recorded struct{ Covered, Passed int }
	// Stages counts distinct failing definitions per stage.
	Stages map[string]int
	Files  []suiteFile
}

type suiteFile struct {
	File string
	// Requests counts search requests built across the standard queries.
	Requests int `json:",omitempty"`
	// Recorded is "pass", "fail" or empty when no fixture exists.
	Recorded string   `json:",omitempty"`
	Failures []string `json:",omitempty"`
}

// expectedFailures is the committed baseline for one pinned tree.
type expectedFailures struct {
	Comment  string `json:",omitempty"`
	Commit   string
	Tree     string
	Failures map[string][]string
}

func runSuite(dir, tree string, recorded *recordedSet) (suiteReport, report, error) {
	options := scanOptions{validate: true, render: true, blockers: true, recorded: recorded}
	r, err := inventoryWithOptions(dir, tree, true, options)
	if err != nil {
		return suiteReport{}, report{}, err
	}
	files, _, err := readVerifiedTree(dir, tree, definitionLimits)
	if err != nil {
		return suiteReport{}, report{}, err
	}
	data := map[string][]byte{}
	for _, f := range files {
		data[f.name] = f.data
	}
	s := suiteReport{Tree: r.Tree, Stages: map[string]int{}}
	byName := map[string]*suiteFile{}
	for _, failure := range r.YAMLFailures {
		byName[failure.File] = &suiteFile{File: failure.File, Failures: []string{"yaml:" + failure.Kind}}
	}
	for _, name := range r.RejectedYAML {
		if byName[name] == nil {
			byName[name] = &suiteFile{File: name, Failures: []string{"yaml:invalid-document"}}
		}
	}
	for _, f := range r.Files {
		sf := suiteStages(f, data[f.File])
		if f.File == "1337x.yml" && tree == "5bf55e6be5285eddc48cfbaccc5ff4a5c0da8800" {
			if kind := check1337x(data[f.File]); kind != "" {
				sf.Failures = append(sf.Failures, "synthetic:"+kind)
			}
		}
		byName[f.File] = &sf
	}
	for _, name := range slices.Sorted(maps.Keys(byName)) {
		sf := byName[name]
		slices.Sort(sf.Failures)
		sf.Failures = slices.Compact(sf.Failures)
		s.Definitions++
		if len(sf.Failures) == 0 {
			s.Clean++
		}
		stages := map[string]bool{}
		for _, failure := range sf.Failures {
			stage, _, _ := strings.Cut(failure, ":")
			stages[stage] = true
		}
		for stage := range stages {
			s.Stages[stage]++
		}
		switch sf.Recorded {
		case "pass":
			s.Recorded.Covered++
			s.Recorded.Passed++
		case "fail":
			s.Recorded.Covered++
		}
		s.Files = append(s.Files, *sf)
	}
	return s, r, nil
}

func suiteStages(f fileResult, data []byte) suiteFile {
	sf := suiteFile{File: f.File}
	add := func(stage, code string) { sf.Failures = append(sf.Failures, stage+":"+code) }
	if v := f.Validation; v != nil && v.Errors > 0 {
		n := 0
		for _, issue := range v.Issues {
			if !issue.Warning {
				add("schema", issue.Kind)
				n++
			}
		}
		if n == 0 {
			add("schema", "invalid")
		}
	}
	for kind := range f.Failures {
		add("compile", kind)
	}
	if f.Render != nil {
		for _, failure := range f.Render.Failures {
			add("render", failure.Kind)
		}
	}
	if b := f.Blockers; b != nil {
		for _, blocker := range b.Blockers {
			code := blocker.Kind
			if blocker.Detail != "" {
				code += ":" + blocker.Detail
			}
			add("blocker", code)
		}
		if !b.Ready && len(b.Blockers) == 0 {
			add("blocker", "not-ready")
		}
	}
	if x := f.Fixtures; x != nil {
		missing := x.Render == nil && len(x.Failures) == 1 && x.Failures[0].Kind == "missing-fixture"
		if !missing {
			sf.Recorded = "pass"
			for _, failure := range x.Failures {
				add("recorded", failure.Kind)
				sf.Recorded = "fail"
			}
			if x.Render != nil {
				for _, failure := range x.Render.Failures {
					add("recorded", "render-"+failure.Kind)
					sf.Recorded = "fail"
				}
			}
			if f.Candidates != f.Compiled {
				sf.Recorded = "fail"
			}
		}
	}
	def, err := Parse(f.File, data)
	if err != nil {
		add("parse", definitionCode(err))
		return sf
	}
	if len(def.Links) == 0 {
		add("request", "no-link")
		return sf
	}
	base, err := url.Parse(def.Links[0])
	if err != nil {
		add("request", "link")
		return sf
	}
	plan, originErr := def.extraSearchOrigins()
	caps := def.Caps()
	for _, q := range suiteQueries {
		if _, ok := caps.Modes[q.Mode]; q.Mode != "" && !ok {
			continue
		}
		requests, err := def.SearchRequests(base, q.Query, def.Config(base, nil), suiteNow)
		switch {
		case err != nil:
			add("request", q.Label+":"+definitionCode(err))
		case len(requests) == 0:
			add("request", q.Label+":none")
		}
		if originErr != nil {
			add("request", q.Label+":"+definitionCode(originErr))
		} else {
			for _, req := range requests {
				if err := plan.check(base, req); err != nil {
					add("request", q.Label+":"+definitionCode(err))
					break
				}
			}
		}
		sf.Requests += len(requests)
	}
	return sf
}

// check1337x exercises the fetched definition against a project-authored
// table. URLs are built and parsed locally. No HTTP client is involved.
func check1337x(data []byte) string {
	def, err := Parse("1337x.yml", data)
	if err != nil {
		return "parse-" + definitionCode(err)
	}
	base, _ := url.Parse("https://fixture.invalid")
	const body = `<table>
<tr><th>Title</th></tr>
<tr><td class="coll-1"><a href="/torrent/11/Heron">Heron Film</a></td>
<td class="coll-2">12</td><td class="coll-3">3</td><td class="coll-4">1 GB</td>
<td class="coll-5">Pat [Film], "A"\B</td><td class="coll-date">7am Sep. 14th</td></tr>
<tr><td class="coll-1"><a href="/torrent/12/Crane">Crane Film</a></td>
<td class="coll-2">8</td><td class="coll-3">2</td><td class="coll-4">2 GB</td>
<td class="coll-5">Sam</td><td class="coll-date">12:25am</td></tr>
</table>`
	for _, test := range []struct {
		uploader string
		want     int
	}{{"", 2}, {`Pat [Film], "A"\B`, 1}, {`"), tr, :contains("`, 0}} {
		config := def.Config(base, map[string]string{"uploader": test.uploader})
		requests, err := def.SearchRequests(base, url.Values{"q": {"Heron Film"}}, config, suiteNow)
		if err != nil {
			return "request-" + definitionCode(err)
		}
		if len(requests) != 4 || !sameHost(requests[0].URL, base) ||
			requests[0].URL.Path != "/sort-search/Heron+Film/time/desc/1/" {
			return "request-shape"
		}
		releases, err := def.Releases(requests[0], requests[0].URL.String(), []byte(body), suiteNow)
		if err != nil {
			return "extract-" + definitionCode(err)
		}
		if len(releases) != test.want || test.want > 0 &&
			(releases[0].Title != "Heron Film" || releases[0].Download != "https://fixture.invalid/torrent/11/Heron" ||
				releases[0].Attributes["seeders"] != "12" ||
				!releases[0].PublishedAt.Equal(time.Date(2026, 9, 14, 7, 0, 0, 0, time.UTC))) ||
			test.want == 2 && !releases[1].PublishedAt.Equal(time.Date(2026, 1, 2, 0, 25, 0, 0, time.UTC)) {
			return "release-mismatch"
		}
	}
	return ""
}

func definitionCode(err error) string {
	var d *DefinitionError
	if errors.As(err, &d) {
		return d.Code
	}
	return "error"
}

// suiteDiff compares the report with the expected failures. It returns the
// failures that are new and the expected ones that no longer occur, both as
// "file<TAB>stage:code" lines in sorted order.
func suiteDiff(s suiteReport, want expectedFailures) (added, fixed []string) {
	got := map[string][]string{}
	for _, f := range s.Files {
		got[f.File] = f.Failures
	}
	for _, name := range slices.Sorted(maps.Keys(got)) {
		for _, failure := range got[name] {
			if !slices.Contains(want.Failures[name], failure) {
				added = append(added, name+"\t"+failure)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want.Failures)) {
		for _, failure := range want.Failures[name] {
			if !slices.Contains(got[name], failure) {
				fixed = append(fixed, name+"\t"+failure)
			}
		}
	}
	return added, fixed
}

func loadExpected(path string) (expectedFailures, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return expectedFailures{}, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var want expectedFailures
	if dec.Decode(&want) != nil || dec.Decode(new(any)) != io.EOF || want.Tree == "" || want.Failures == nil {
		return expectedFailures{}, errors.New("expected one expected-failures document with Tree and Failures")
	}
	return want, nil
}

func expectedFrom(s suiteReport, commit string) expectedFailures {
	want := expectedFailures{
		Comment: "Generated by v11inventory -suite -write-expected. Each entry is a known golden-suite failure; " +
			"CI fails on any failure not listed here and on any listed failure that no longer occurs.",
		Commit: commit, Tree: s.Tree, Failures: map[string][]string{},
	}
	for _, f := range s.Files {
		if len(f.Failures) > 0 {
			want.Failures[f.File] = f.Failures
		}
	}
	return want
}

// suiteMarkdown writes a short summary for a CI job summary.
func suiteMarkdown(w io.Writer, s suiteReport, added, fixed []string, compared bool) {
	fmt.Fprintf(w, "## Cardigann golden suite\n\nTree `%s`: %d definitions, %d with no failure in any stage. "+
		"Recorded fixtures cover %d definitions, %d passing.\n\n", s.Tree, s.Definitions, s.Clean, s.Recorded.Covered, s.Recorded.Passed)
	fmt.Fprintln(w, "| Stage | Failing definitions |\n| --- | ---: |")
	for _, stage := range []string{"yaml", "schema", "compile", "render", "parse", "request", "blocker", "recorded"} {
		fmt.Fprintf(w, "| %s | %d |\n", stage, s.Stages[stage])
	}
	if !compared {
		return
	}
	fmt.Fprintf(w, "\n%d new failures, %d listed failures no longer occur.\n", len(added), len(fixed))
	for _, group := range []struct {
		title string
		lines []string
	}{{"New failures (not in the expected-failures list)", added}, {"Fixed (remove from the expected-failures list)", fixed}} {
		if len(group.lines) == 0 {
			continue
		}
		fmt.Fprintf(w, "\n### %s\n\n", group.title)
		for _, line := range group.lines {
			name, failure, _ := strings.Cut(line, "\t")
			fmt.Fprintf(w, "- `%s` `%s`\n", name, failure)
		}
	}
}

// suiteMain runs -suite mode and returns the exit status.
func suiteMain(dir, tree string, recorded *recordedSet, expectPath, writePath, commit, summaryPath, reportPath string) int {
	s, full, err := runSuite(dir, tree, recorded)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if reportPath != "" {
		if err := writeJSON(reportPath, full); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	if writePath != "" {
		if err := writeJSON(writePath, expectedFrom(s, commit)); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	encoder := json.NewEncoder(os.Stdout)
	encoder.SetIndent("", "  ")
	if err := encoder.Encode(s); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	status := 0
	var added, fixed []string
	compared := expectPath != ""
	if compared {
		want, err := loadExpected(expectPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		if want.Tree != s.Tree {
			fmt.Fprintf(os.Stderr, "expected-failures tree %s does not match verified tree %s\n", want.Tree, s.Tree)
			return 1
		}
		added, fixed = suiteDiff(s, want)
		for _, line := range added {
			fmt.Fprintln(os.Stderr, "new failure\t"+line)
		}
		for _, line := range fixed {
			fmt.Fprintln(os.Stderr, "fixed, remove from list\t"+line)
		}
		if len(added)+len(fixed) > 0 {
			status = 1
		}
	} else if writePath == "" && s.Clean != s.Definitions {
		status = 1
	}
	if recorded != nil && recorded.unknown > 0 {
		fmt.Fprintf(os.Stderr, "%d recorded fixtures name no definition\n", recorded.unknown)
		status = 1
	}
	if summaryPath != "" {
		f, err := os.OpenFile(summaryPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		suiteMarkdown(f, s, added, fixed, compared)
		if err := f.Close(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
	}
	fmt.Fprintf(os.Stderr, "%d definitions, %d clean, %d recorded (%d passing), %d new failures, %d fixed\n",
		s.Definitions, s.Clean, s.Recorded.Covered, s.Recorded.Passed, len(added), len(fixed))
	return status
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}
