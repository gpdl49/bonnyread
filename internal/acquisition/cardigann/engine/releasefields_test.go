package engine

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/acquisition/cardigann"
)

// Generated independently with git hash-object and git mktree --missing on
// testdata/releasefields/definitions.
const releaseFieldsTree = "b10886187d56fbb6d767a408483aebd750f514ae"

const releaseFieldsDefinitions = "testdata/releasefields/definitions"

// releaseFieldValues lists strings from the release field fixtures that must
// never appear in a report.
var releaseFieldValues = []string{"Grebe Alpha", "Smew One", "grebe.invalid", "smew.invalid", "ABCDEF0123", "Remux", "private-fixture-value"}

func loadReleaseFieldCases(t *testing.T) *goldenManifest {
	t.Helper()
	manifest, err := loadCases("testdata/releasefields/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func runReleaseFieldInventory(t *testing.T, manifest *goldenManifest) (report, string) {
	t.Helper()
	r, err := inventoryWithOptions(releaseFieldsDefinitions, releaseFieldsTree, true,
		scanOptions{validate: true, render: true, fixtures: manifest, blockers: true})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range releaseFieldValues {
		if strings.Contains(string(data), v) {
			t.Fatalf("report leaks %q: %s", v, data)
		}
	}
	return r, string(data)
}

func TestReleaseFieldFixtures(t *testing.T) {
	r, data := runReleaseFieldInventory(t, loadReleaseFieldCases(t))
	if len(r.Files) != 2 || r.failedFiles() != 0 {
		t.Fatalf("report %s", data)
	}
	for i, want := range []struct {
		file              string
		candidates, cases int
	}{
		{"grebe.yml", 2, 2},
		{"smew.yml", 2, 2},
	} {
		f := r.Files[i]
		if f.File != want.file || f.Validation == nil || f.Validation.Errors+f.Validation.Warnings != 0 ||
			f.Candidates != want.candidates || f.Compiled != want.candidates || f.Render.Rendered != want.candidates ||
			f.Fixtures.Cases != want.cases || f.Fixtures.Passed != want.cases || !f.Blockers.Ready {
			t.Fatalf("file %d report %s", i, data)
		}
	}
	if _, again := runReleaseFieldInventory(t, loadReleaseFieldCases(t)); again != data {
		t.Fatal("nondeterministic report")
	}
}

func TestReleaseFieldFixtureFailures(t *testing.T) {
	smewRow := func(extra string) func(*goldenCase) {
		return func(c *goldenCase) {
			c.Body = json.RawMessage(`{"data":[{"name":"private-fixture-value","link":"/dl/9","completed":"1","freeleech_factor":"1","tmdb":"1","hash":"h"` + extra + `}]}`)
		}
	}
	for _, tc := range []struct {
		name, file string
		change     func(*goldenCase)
		kind       string
	}{
		{"grabs above int32", "smew.yml", smewRow(`,"completed":"2147483648"`), "invalid-field"},
		{"grabs with a nonzero fraction", "smew.yml", smewRow(`,"completed":"1,000.5"`), "invalid-field"},
		{"grabs with a decimal point after the fraction", "smew.yml", smewRow(`,"completed":"1,2.3.4"`), "invalid-field"},
		{"grabs with non-ASCII digits", "smew.yml", smewRow(`,"completed":"\u0661\u0662"`), "invalid-field"},
		{"volume factor without digits", "smew.yml", smewRow(`,"freeleech_factor":"."`), "invalid-field"},
		{"volume factor beyond double", "smew.yml", smewRow(`,"freeleech_factor":"1` + strings.Repeat("0", 400) + `"`), "unsupported-number"},
		{"missing required volume factor", "smew.yml", func(c *goldenCase) {
			c.Body = json.RawMessage(`{"data":[{"name":"n","link":"/dl/9","completed":"1","tmdb":"1","hash":"h"}]}`)
		}, "invalid-field"},
		{"converted value differs", "smew.yml", func(c *goldenCase) {
			c.Body = json.RawMessage(strings.Replace(string(c.Body), `"0.00001"`, `"0.0001"`, 1))
		}, "releases-mismatch"},
		{"poster outside HTTP", "grebe.yml", func(c *goldenCase) {
			c.Body = jsonString(strings.Replace(mustString(t, c.Body), `src="/img/1.jpg"`, `src="ftp://private-fixture-value/1.jpg"`, 1))
		}, "unsupported-poster"},
		{"genre order and duplicates", "grebe.yml", func(c *goldenCase) {
			c.Body = jsonString(strings.Replace(mustString(t, c.Body), "Drama, Sci_Fi / Drama", "Sci_Fi / Drama", 1))
		}, "releases-mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := loadReleaseFieldCases(t)
			cases := manifest.Definitions[tc.file]
			tc.change(&cases[0])
			r, data := runReleaseFieldInventory(t, manifest)
			index := 0
			if tc.file == "smew.yml" {
				index = 1
			}
			f := r.Files[index].Fixtures
			if r.failedFiles() != 1 || f.Passed != len(cases)-1 || len(f.Failures) != 1 || f.Failures[0] != (fixtureFailure{1, tc.kind}) {
				t.Fatalf("report %s", data)
			}
		})
	}
}

func TestReleaseFieldRecordedFixtures(t *testing.T) {
	manifest := loadReleaseFieldCases(t)
	dir := t.TempDir()
	for name, cases := range manifest.Definitions {
		def, err := os.ReadFile(filepath.Join(releaseFieldsDefinitions, name))
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(recordedFixture{Tree: releaseFieldsTree, Definition: name, Blob: hex.EncodeToString(objectID("blob", def)), Cases: cases})
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, name+".json"), data)
	}
	r, data := runRecordedInventory(t, releaseFieldsDefinitions, releaseFieldsTree, dir, testTreeID(t, dir))
	s := r.Recorded
	if r.failedFiles() != 0 || s == nil || s.Covered != 2 || s.Passed != 2 || s.Cases != 4 || s.CasesPassed != 4 ||
		s.Templates != 4 || s.TemplatesRendered != 4 {
		t.Fatalf("report %s", data)
	}
}

func TestCoerceInteger(t *testing.T) {
	for _, tc := range []struct {
		value string
		bits  int
		want  int64
		err   bool
	}{
		{"1,204", 32, 1204, false},
		{"2.5k", 32, 25, false}, // '.' reads as a group separator without ','
		{"1.2.3", 32, 123, false},
		{"", 32, 0, false},
		{"N/A", 32, 0, false},
		{"-3", 32, 3, false},
		{"5,", 32, 5, false},
		{"0.0", 32, 0, false},
		{"1,000.0", 32, 1000, false},
		{"1,000.50", 32, 0, true},
		{"1.5,0", 32, 0, true},
		{"1,2.3.4", 32, 0, true},
		{",5", 32, 0, true},
		{".", 32, 0, true},
		{"2147483647", 32, math.MaxInt32, false},
		{"2147483648", 32, 0, true},
		{"2147483648", 64, 2147483648, false},
		{"9223372036854775808", 64, 0, true},
		{"00000000000000000000001", 64, 1, false},
		{"\u0661", 32, 0, true},
		{"\U0001D7CF7", 32, 7, false}, // char.IsDigit sees surrogates, not digits
	} {
		got, err := coerceInteger(tc.value, tc.bits)
		if got != tc.want || (err != nil) != tc.err || err != nil && !errors.Is(err, errConversionThrows) {
			t.Errorf("%q/%d: got %d, %v", tc.value, tc.bits, got, err)
		}
	}
}

func TestCoerceAndFormatDouble(t *testing.T) {
	for _, tc := range []struct{ value, result, attribute string }{
		{"0.25", "0.25", "0.25"},
		{"1,0", "1", "1"},
		{"1.234.5", "1234.5", "1234.5"},
		{"", "0", "0"},
		{"5.", "5", "5"},
		{"x0.5x", "0.5", "0.5"},
		{"0.0001", "0.0001", "0.0001"},
		{"0.00001", "1E-05", "0.00001"},
		{"0.0000123", "1.23E-05", "0.0000123"},
		{"1000000000000000", "1000000000000000", "1000000000000000"},
		{"10000000000000000", "10000000000000000", "10000000000000000"},
		{"100000000000000000", "1E+17", "100000000000000000"},
		{"12345678901234567", "12345678901234568", "12345678901234568"},
		{"123456789012345678", "1.2345678901234568E+17", "123456789012345680"},
	} {
		f, err := coerceDouble(tc.value)
		if err != nil || formatDotNetDouble(f) != tc.result || formatAttributeDouble(f) != tc.attribute {
			t.Errorf("%q: got %v %q %q, %v", tc.value, f, formatDotNetDouble(f), formatAttributeDouble(f), err)
		}
	}
	if got := formatDotNetDouble(1.5e300); got != "1.5E+300" {
		t.Errorf("1.5e300: %q", got)
	}
	if _, err := coerceDouble("."); !errors.Is(err, errConversionThrows) {
		t.Errorf("dot: %v", err)
	}
	if _, err := coerceDouble("\u0663"); !errors.Is(err, errConversionThrows) {
		t.Errorf("non-ASCII digit: %v", err)
	}
	if _, err := coerceDouble("9" + strings.Repeat("9", 400)); !errors.Is(err, errNumberUnsupported) {
		t.Errorf("infinity: %v", err)
	}
}

func TestLongFromString(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  int32
		err   bool
	}{
		{"https://www.imdb.com/title/tt0133093/", 133093, false},
		{"tmdb:603x604", 603, false},
		{"none", 0, false},
		{"\u0661\u0662 7", 7, false}, // only ASCII digits form the run
		{"4294967297", 1, false},     // unchecked (int) cast
		{"2147483648", math.MinInt32, false},
		{"tt99999999999999999999", 0, true},
	} {
		got, err := longFromString(tc.value)
		if got != tc.want || (err != nil) != tc.err {
			t.Errorf("%q: got %d, %v", tc.value, got, err)
		}
	}
}

func TestSplitGenres(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{"Drama, Sci_Fi / Drama", "Drama|Sci Fi"},
		{"a_b, a b", "a b|a|b"},
		{"[Action](Comedy).Horror;War|Kids:\"News\"", "Action|Comedy|Horror|War|Kids|News"},
		{" \u00a0 , ", ""},
		{"drama Drama", "drama|Drama"},
	} {
		if got := strings.Join(splitGenres(tc.value), "|"); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestReleaseFieldSemantics(t *testing.T) {
	const prefix = "search:\n  rows: {selector: r}\n  fields:\n    title: {selector: t}\n    download: {selector: d}\n"
	for _, tc := range []struct {
		name, fields, body, want, kind string
	}{
		{"implicit optional uses its default", "    description: {selector: s, default: 'n/a'}\n",
			`{"r":[{"t":"a","d":"/1"}]}`, "a [] 0 map[description:n/a]", ""},
		{"implicit optional ID that throws is unset", "    imdbid: {selector: i, default: 5}\n",
			`{"r":[{"t":"a","d":"/1","i":"tt99999999999999999999"}]}`, "a [] 0 map[]", ""},
		{"zero ID is no ID", "    tmdbid: {selector: i}\n", `{"r":[{"t":"a","d":"/1","i":"tt0"}]}`, "a [] 0 map[]", ""},
		{"later zero ID clears the earlier one", "    imdb: {selector: i}\n    imdbid: {selector: j}\n",
			`{"r":[{"t":"a","d":"/1","i":"tt1","j":"x"}]}`, "a [] 0 map[]", ""},
		{"required blank grabs is zero", "    grabs: {selector: g}\n", `{"r":[{"t":"a","d":"/1","g":" "}]}`, "a [] 0 map[grabs:0]", ""},
		{"optional throw is unset without default", "    minimumseedtime: {selector: m, optional: true, default: 9}\n",
			`{"r":[{"t":"a","d":"/1","m":"99999999999999999999"}]}`, "a [] 0 map[]", ""},
		{"required blank infohash is not an attribute", "    infohash: {selector: h}\n", `{"r":[{"t":"a","d":"/1","h":""}]}`, "a [] 0 map[]", ""},
		{"text attributes", "    author: {selector: x}\n    track: {text: '{{ .Result.author }}-2'}\n",
			`{"r":[{"t":"a","d":"/1","x":"Ann"}]}`, "a [] 0 map[author:Ann track:Ann-2]", ""},
		{"converted .Result text", "    downloadvolumefactor: {text: '0,50'}\n    _x: {text: '{{ .Result.downloadvolumefactor }}'}\n    files: {text: '{{ .Result._x }}'}\n",
			`{"r":[{"t":"a","d":"/1"}]}`, "a [] 0 map[downloadvolumefactor:0.5 files:5]", ""},
		{"named intermediate binds .Result", "    title_raw: {selector: t}\n    details: {text: '/x/{{ .Result.title_raw }}'}\n",
			`{"r":[{"t":"a","d":"/1"}]}`, "a [] 0 map[]", ""},
		{"banner is an implicitly optional intermediate", "    banner: {selector: b}\n", `{"r":[{"t":"a","d":"/1"}]}`, "a [] 0 map[]", ""},
		{"magnet stays unsupported", "    magnet: {selector: m}\n", `{"r":[]}`, "", "unsupported-fields"},
		{"categorydesc stays unsupported", "    categorydesc: {selector: m}\n", `{"r":[]}`, "", "unsupported-fields"},
		{"field-name modifier stays unsupported", "    description|append: {selector: m}\n", `{"r":[]}`, "", "unsupported-field-modifier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, kind := summarize(t, prefix+tc.fields, tc.body, "json", cardigann.SearchValues{})
			if got != tc.want || kind != tc.kind {
				t.Fatalf("releases %q, failure %q", got, kind)
			}
		})
	}
	// poster is implicitly optional even with optional: false, so a poster
	// that does not parse leaves the field unset instead of failing the case.
	if _, kind := summarize(t, prefix+"    poster: {selector: p, optional: false}\n", `{"r":[{"t":"a","d":"/1","p":"http://[::1"}]}`, "json", cardigann.SearchValues{}); kind != "" {
		t.Fatalf("poster is implicitly optional: %q", kind)
	}
}

func TestResolvePoster(t *testing.T) {
	base, _ := url.Parse("https://fixture.invalid/a/b")
	for _, tc := range []struct {
		value, want string
		err         error
	}{
		{"c.jpg", "https://fixture.invalid/a/c.jpg", nil},
		{"//cdn.invalid/p.jpg", "https://cdn.invalid/p.jpg", nil},
		{"data:image/png;base64,AA", "", errPosterUnsupported},
		{"http://[::1", "", errConversionThrows},
	} {
		got, err := resolvePoster(base, tc.value)
		if got != tc.want || !errors.Is(err, tc.err) {
			t.Errorf("%q: got %q, %v", tc.value, got, err)
		}
	}
}

func TestNumericInputs(t *testing.T) {
	search := htmlSearch(t, "search:\n  inputs:\n    a: 1\n    b: true\n    c: 1.50\n    d: 0x1F\n    e: '{{ .Keywords }}'\n")
	out := map[string]string{}
	if kind := renderInputs(out, field(search, "inputs"), cardigann.SearchValues{Keywords: "k"}); kind != "" {
		t.Fatalf("failure %q", kind)
	}
	want := map[string]string{"a": "1", "b": "true", "c": "1.50", "d": "0x1F", "e": "k"}
	for k, v := range want {
		if out[k] != v {
			t.Fatalf("inputs %v", out)
		}
	}
	for _, source := range []string{"search:\n  inputs:\n    a: ~\n", "search:\n  inputs:\n    a: [1]\n", "search:\n  inputs:\n    a:\n"} {
		if kind := renderInputs(map[string]string{}, field(htmlSearch(t, source), "inputs"), cardigann.SearchValues{}); kind != "unsupported-input" {
			t.Errorf("%q: failure %q", source, kind)
		}
	}
}
