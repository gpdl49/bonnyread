package engine

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v4"
)

// Generated independently with git hash-object and git mktree --missing on
// testdata/dates/definitions.
const datesTree = "8c03e5e0dd42c32a34ce86a5c80e09a67a20e2c7"

const datesDefinitions = "testdata/dates/definitions"

// dateValues lists strings from the date fixtures that must never appear in
// a report.
var dateValues = []string{"Finch One", "Linnet Alpha", "finch.invalid", "linnet.invalid", "Saturday at", "private-fixture-value"}

var testNow = time.Date(2026, time.December, 24, 12, 0, 0, 0, time.UTC)

func loadDateCases(t *testing.T) *goldenManifest {
	t.Helper()
	manifest, err := loadCases("testdata/dates/cases.json")
	if err != nil {
		t.Fatal(err)
	}
	return manifest
}

func runDateInventory(t *testing.T, manifest *goldenManifest) (report, string) {
	t.Helper()
	r, err := inventoryWithOptions(datesDefinitions, datesTree, true, scanOptions{validate: true, render: true, fixtures: manifest})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range dateValues {
		if strings.Contains(string(data), v) {
			t.Fatalf("report leaks %q: %s", v, data)
		}
	}
	return r, string(data)
}

func TestDateFixtures(t *testing.T) {
	r, data := runDateInventory(t, loadDateCases(t))
	if len(r.Files) != 2 || r.failedFiles() != 0 {
		t.Fatalf("report %s", data)
	}
	for i, want := range []struct {
		file              string
		candidates, cases int
	}{
		{"finch.yml", 3, 2},
		{"linnet.yml", 2, 2},
	} {
		f := r.Files[i]
		if f.File != want.file || f.Validation == nil || f.Validation.Errors+f.Validation.Warnings != 0 ||
			f.Candidates != want.candidates || f.Compiled != want.candidates || f.Render.Rendered != want.candidates ||
			f.Fixtures.Cases != want.cases || f.Fixtures.Passed != want.cases {
			t.Fatalf("file %d report %s", i, data)
		}
	}
	if _, again := runDateInventory(t, loadDateCases(t)); again != data {
		t.Fatal("nondeterministic report")
	}
}

func TestDateFixtureFailures(t *testing.T) {
	finchRow := func(row string) func(*goldenCase) {
		return func(c *goldenCase) { c.Body = json.RawMessage(`{"data":[` + row + `]}`) }
	}
	for _, tc := range []struct {
		name, file string
		index      int
		change     func(*goldenCase)
		kind       string
	}{
		{"JSON case without a clock", "finch.yml", 0, func(c *goldenCase) { c.Now = nil }, "date-clock"},
		{"HTML case without a clock", "linnet.yml", 0, func(c *goldenCase) { c.Now = nil }, "date-clock"},
		{"required JSON date throws", "finch.yml", 0,
			finchRow(`{"name":"private-fixture-value","link":"/1","size":"1","added":"n/a"}`), "invalid-field"},
		{"timeago unit throws and leaves the date blank", "finch.yml", 0,
			finchRow(`{"name":"x","link":"/1","size":"1","age":"3 fortnights ago"}`), "invalid-field"},
		{"date outside the subset", "finch.yml", 0,
			finchRow(`{"name":"x","link":"/1","size":"1","added":"Dec 24, 2026"}`), "unsupported-date"},
		{"non-ASCII date", "finch.yml", 0,
			finchRow(`{"name":"x","link":"/1","size":"1","added":"2026-12-24\u00a010:00"}`), "unsupported-date"},
		{"non-ASCII size", "finch.yml", 0,
			finchRow(`{"name":"x","link":"/1","size":"\u0661 GB","added":"1"}`), "unsupported-size"},
		{"size beyond int64", "finch.yml", 0,
			finchRow(`{"name":"x","link":"/1","size":"9000000 TB","added":"1"}`), "unsupported-size"},
		{"required JSON size throws", "finch.yml", 0,
			finchRow(`{"name":"x","link":"/1","size":".","added":"1"}`), "invalid-field"},
		{"HTML row with a throwing size is skipped", "linnet.yml", 0, func(c *goldenCase) {
			c.Body = jsonString(`<table class="torrents"><tbody><tr><td><a class="title">private-fixture-value</a></td>` +
				`<td class="size">.</td><td class="added">now</td><td><a href="/dl/1.torrent">DL</a></td></tr></tbody></table>`)
		}, "releases-mismatch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			manifest := loadDateCases(t)
			cases := manifest.Definitions[tc.file]
			tc.change(&cases[tc.index])
			r, data := runDateInventory(t, manifest)
			index := 0
			if tc.file == "linnet.yml" {
				index = 1
			}
			f := r.Files[index].Fixtures
			if r.failedFiles() != 1 || f.Passed != len(cases)-1 || len(f.Failures) != 1 || f.Failures[0] != (fixtureFailure{tc.index + 1, tc.kind}) {
				t.Fatalf("report %s", data)
			}
		})
	}
}

func TestDateRecordedFixtures(t *testing.T) {
	manifest := loadDateCases(t)
	dir := t.TempDir()
	for name, cases := range manifest.Definitions {
		def, err := os.ReadFile(filepath.Join(datesDefinitions, name))
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(recordedFixture{Tree: datesTree, Definition: name, Blob: hex.EncodeToString(objectID("blob", def)), Cases: cases})
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(dir, name+".json"), data)
	}
	r, data := runRecordedInventory(t, datesDefinitions, datesTree, dir, testTreeID(t, dir))
	s := r.Recorded
	if r.failedFiles() != 0 || s == nil || s.Covered != 2 || s.Passed != 2 || s.Cases != 4 || s.CasesPassed != 4 ||
		s.Templates != 5 || s.TemplatesRendered != 5 {
		t.Fatalf("report %s", data)
	}
	for _, v := range dateValues {
		if strings.Contains(data, v) {
			t.Fatalf("report leaks %q: %s", v, data)
		}
	}
}

func TestFromUnknown(t *testing.T) {
	now := clock{now: testNow, set: true}
	at := func(s string) time.Time {
		v, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, tc := range []struct {
		in   string
		want string // RFC 3339, or empty with err
		err  error
	}{
		{"Thu, 24 Dec 2026 04:30:00 +0", "2026-12-24T04:30:00Z", nil},
		{" Thu, 24 Dec 2026 04:30:00 +05 ", "2026-12-23T23:30:00Z", nil},
		{"thu, 24 dec 2026 04:30:00 +0", "2026-12-24T04:30:00Z", nil},
		{"0", "1970-01-01T00:00:00Z", nil},
		{"1766577600", "2025-12-24T12:00:00Z", nil},
		{"253402300800", "", errDateInvalid},
		{"NOW", "2026-12-24T12:00:00Z", nil},
		{"unknown", "2026-12-24T12:00:00Z", nil},
		{"1 day ago", "2026-12-23T12:00:00Z", nil},
		{"3 fortnights ago", "", errDateInvalid},
		{"today", "2026-12-24T00:00:00Z", nil},
		{"Today at 7:05", "2026-12-24T07:05:00Z", nil},
		{"yesterday, 23:59:59", "2026-12-23T23:59:59Z", nil},
		{"Tomorrow 01:00", "2026-12-25T01:00:00Z", nil},
		{"Thursday at 09:00", "2026-12-24T09:00:00Z", nil},
		{"monday at 9:00", "2026-12-21T09:00:00Z", nil},
		{"12-25", "2026-12-25T00:00:00Z", nil},
		{"1-2 10:00", "2026-01-02T10:00:00Z", nil},
		{"2026-07-04", "2026-07-04T00:00:00Z", nil},
		{"2026-07-04T18:05:09", "2026-07-04T18:05:09Z", nil},
		{"", "", errDateInvalid},
		{"n/a", "", errDateInvalid},
		{"Today at 7pm", "", errDateUnsupported},
		{"1 Jan 10:30", "", errDateUnsupported},
		{"Dec 24, 2026", "", errDateUnsupported},
		// DateTimeRoutines: the seconds need a non-word character after
		// them, so "05Z" backtracks to hh:mm and the zone is ignored.
		{"2026-12-24T10:00:05Z", "2026-12-24T10:00:00Z", nil},
		{"2021-10-25T16:44:43Z", "2021-10-25T16:44:00Z", nil},
		{"2026-12-24T10:00:05.123Z", "2026-12-24T10:00:05Z", nil},
		{"2026-12-24T10:00:05+05:00", "2026-12-24T10:00:05Z", nil},
		{"2026-12-24 10:00:05 UTC", "2026-12-24T10:00:05Z", nil},
		{"2026-12-24 10:00:05 EST", "2026-12-24T10:00:05Z", nil},
		{"2026-12-24 1:30 PM", "2026-12-24T13:30:00Z", nil},
		{"2026-12-24 12:30 am", "2026-12-24T00:30:00Z", nil},
		{"2026-12-24 12:30 AMX", "2026-12-24T12:30:00Z", nil},
		{"2026-12-24, 08:15", "2026-12-24T08:15:00Z", nil},
		{"2026-12-24 at 08:15", "2026-12-24T08:15:00Z", nil},
		{"2026-12-24 (Thu)", "2026-12-24T00:00:00Z", nil},
		{"2026-12-24 25:00", "2026-12-24T00:00:00Z", nil},
		{"2026-12-24T10:00x", "2026-12-24T00:00:00Z", nil},
		{"2026-12-245", "", errDateUnsupported},
		{"2026-12-24 01.02.2025", "", errDateUnsupported},
		{"2026-12-24 1/2/25", "", errDateUnsupported},
		{"2026-02-30", "", errDateUnsupported},
		{"0999-01-01", "", errDateUnsupported},
		{"24.12.2026", "", errDateUnsupported},
		{"10:30", "", errDateUnsupported},
		{"heute\u00a0morgen", "", errDateUnsupported},
		{"heute\u00a0", "", errDateInvalid},
	} {
		got, err := fromUnknown(tc.in, now)
		if tc.err != nil {
			if !errors.Is(err, tc.err) {
				t.Errorf("fromUnknown(%q) error = %v, want %v", tc.in, err, tc.err)
			}
			continue
		}
		if err != nil || !got.Equal(at(tc.want)) || got.Location() != time.UTC {
			t.Errorf("fromUnknown(%q) = %v, %v, want %s", tc.in, got, err, tc.want)
		}
	}
	for _, in := range []string{"now", "1 hour ago", "today", "friday at 10:00", "12-25"} {
		if _, err := fromUnknown(in, clock{}); !errors.Is(err, errDateClock) {
			t.Errorf("fromUnknown(%q) without a clock: %v", in, err)
		}
	}
	for _, in := range []string{"Thu, 24 Dec 2026 04:30:00 +0", "1766577600", "2026-07-04 18:05", "n/a"} {
		if _, err := fromUnknown(in, clock{}); errors.Is(err, errDateClock) {
			t.Errorf("fromUnknown(%q) needs no clock", in)
		}
	}
}

func TestFromTimeAgo(t *testing.T) {
	now := clock{now: testNow, set: true}
	for _, tc := range []struct {
		in   string
		want time.Duration
		err  error
	}{
		{"2 hours, 30 mins ago", 150 * time.Minute, nil},
		{"1 week and 2 days", 9 * 24 * time.Hour, nil},
		{"1.5h", 90 * time.Minute, nil},
		{"1.2.5 s", 12500 * time.Millisecond, nil},
		{"45 sec 2 min 1 hr", time.Hour + 2*time.Minute + 45*time.Second, nil},
		{"1 mo", 30 * 24 * time.Hour, nil},
		{"1 year", 365 * 24 * time.Hour, nil},
		// float32(0.1) days truncated to whole 100 ns ticks.
		{"0.1 day", 86400001287 * 100 * time.Nanosecond, nil},
		{"just now", 0, nil},
		{"recently", 0, nil},
		{"5 fortnights", 0, errDateInvalid},
		{". days", 0, errDateInvalid},
		{"99999999999999999999 years", 0, errDateInvalid},
		{"5000 years", 0, errDateInvalid},
		{"2\u00a0days", 0, errDateUnsupported},
	} {
		got, err := fromTimeAgo(tc.in, now)
		if tc.err != nil {
			if !errors.Is(err, tc.err) {
				t.Errorf("fromTimeAgo(%q) error = %v, want %v", tc.in, err, tc.err)
			}
			continue
		}
		if err != nil || !got.Equal(testNow.Add(-tc.want)) {
			t.Errorf("fromTimeAgo(%q) = %v, %v, want %v", tc.in, got, err, testNow.Add(-tc.want))
		}
	}
	if _, err := fromTimeAgo("1 day", clock{}); !errors.Is(err, errDateClock) {
		t.Errorf("fromTimeAgo without a clock: %v", err)
	}
	if _, err := fromTimeAgo("5 fortnights", clock{}); !errors.Is(err, errDateInvalid) {
		t.Errorf("fromTimeAgo checks units before the clock: %v", err)
	}
}

func TestParseBytes(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want int64
		err  error
	}{
		{"1.5 GB", 1610612736, nil},
		{"700 MiB", 734003200, nil},
		{"700 MIB", 700, nil}, // the i is removed before lowercasing
		{"1,5 KB", 1536, nil},
		{"1,234,567", 1234, nil},
		{"1.37 GB", 1471026298, nil},
		{"3.5 kb", 3584, nil},
		{"2 TB", 2199023255552, nil},
		{"1.5 GB (1,610,612,736 bytes)", 162790655856910272, nil}, // digits 151610612.736 GB
		{"12345", 12345, nil},
		{"", 0, nil},
		{"N/A", 0, nil},
		{"5.", 5, nil},
		{".", 0, errSizeInvalid},
		{"9000000 TB", 0, errSizeUnsupported},
		{strings.Repeat("9", 400), 0, errSizeUnsupported},
		{"\u0661 GB", 0, errSizeUnsupported},
	} {
		got, err := parseBytes(tc.in)
		if tc.err != nil {
			if !errors.Is(err, tc.err) {
				t.Errorf("parseBytes(%q) error = %v, want %v", tc.in, err, tc.err)
			}
			continue
		}
		if err != nil || got != tc.want {
			t.Errorf("parseBytes(%q) = %d, %v, want %d", tc.in, got, err, tc.want)
		}
	}
}

func TestNetFormatCompile(t *testing.T) {
	for _, format := range []string{"d", "", "yyy", "yyyyy", "MMMMM", "fffffffff", "HHH", "t", "ss.FFF", "g yyyy", "yyyy K",
		"'GMT' HH", "yyyy-MM-dd yy", "HH hh", "'unterminated", `yyyy\`, "%", "%dd", "zzzz"} {
		if _, ok := compileNetFormat(format); ok {
			t.Errorf("compileNetFormat(%q) succeeded", format)
		}
	}
	for _, format := range []string{"yyyy-MM-dd", "%d", "dd MMM yy", `"T"HH\:mm`, "ddd, dd MMM yyyy HH':'mm':'ss z"} {
		if _, ok := compileNetFormat(format); !ok {
			t.Errorf("compileNetFormat(%q) failed", format)
		}
	}
}

func TestNetFormatParse(t *testing.T) {
	now := clock{now: testNow, set: true}
	for _, tc := range []struct {
		format, in, want string // want empty when the parse fails
		err              error
	}{
		{"yyyy-MM-dd HH:mm:ss", "2026-12-24 10:11:12", "2026-12-24T10:11:12Z", nil},
		{"yyyy-MM-dd HH:mm:ss", "2026-12-24 10:11:12 ", "", nil},
		{"yyyy-MM-dd HH:mm:ss", "2026-1-24 10:11:12", "", nil},
		{"d/M/yyyy H:mm", "4/7/2026 9:05", "2026-07-04T09:05:00Z", nil},
		{"d/M/yyyy H:mm", "24/12/2026 19:05", "2026-12-24T19:05:00Z", nil},
		{"dd/MM/yy", "01/02/49", "2049-02-01T00:00:00Z", nil},
		{"dd/MM/yy", "01/02/50", "1950-02-01T00:00:00Z", nil},
		{"dd MMM yyyy", "04 jUL 2026", "2026-07-04T00:00:00Z", nil},
		{"MMMM d, yyyy", "september 9, 2026", "2026-09-09T00:00:00Z", nil},
		{"MMMM d, yyyy", "Sept 9, 2026", "", nil},
		{"dddd, dd MMM yyyy", "Thursday, 24 Dec 2026", "2026-12-24T00:00:00Z", nil},
		{"ddd, dd MMM yyyy", "Fri, 24 Dec 2026", "", nil},
		{"yyyy-MM-dd hh:mm tt", "2026-12-24 12:30 AM", "2026-12-24T00:30:00Z", nil},
		{"yyyy-MM-dd hh:mm tt", "2026-12-24 01:30 PM", "2026-12-24T13:30:00Z", nil},
		{"yyyy-MM-dd hh:mm tt", "2026-12-24 13:30 AM", "", nil},
		{"yyyy-MM-dd hh:mm tt", "2026-12-24 01:30 pm", "2026-12-24T13:30:00Z", nil},
		{"yyyy-MM-dd HH:mm:ss.fff", "2026-12-24 10:11:12.345", "2026-12-24T10:11:12.345Z", nil},
		{"yyyy-MM-dd HH:mm:ss.fff", "2026-12-24 10:11:12.34", "", nil},
		{"yyyy-MM-ddTHH:mm:sszzz", "2026-12-24T10:00:00+05:30", "2026-12-24T04:30:00Z", nil},
		{"yyyy-MM-ddTHH:mm:sszzz", "2026-12-24T10:00:00-0130", "2026-12-24T11:30:00Z", nil},
		{"yyyy-MM-ddTHH:mm:sszzz", "2026-12-24T10:00:00+15:00", "", nil},
		{"yyyy-MM-dd HH:mm zz", "2026-12-24 10:00 -07", "2026-12-24T17:00:00Z", nil},
		{"yyyy-MM-dd HH:mm z", "2026-12-24 10:00 +5", "2026-12-24T05:00:00Z", nil},
		{"yyyy-MM-dd HH:mm z", "2026-12-24 10:00 5", "", nil},
		{"yyyy-MM-dd'T'HH", "2026-12-24T07", "2026-12-24T07:00:00Z", nil},
		{"yyyy-MM-dd", "2026-02-29", "", nil},
		{"HH:mm", "07:05", "2026-12-24T07:05:00Z", nil},
		{"dd/MM HH:mm", "02/03 07:05", "2026-03-02T07:05:00Z", nil},
		{"yyyy HH:mm", "2025 07:05", "2025-01-01T07:05:00Z", nil},
		{"MM/yyyy", "03/2025", "2025-03-01T00:00:00Z", nil},
		{"HH:mm zzz", "07:05 +01:00", "", errDateUnsupported},
		{"dd/MM/yyyy", "24/12/2026\u00a0", "", errDateUnsupported},
	} {
		f, ok := compileNetFormat(tc.format)
		if !ok {
			t.Fatalf("compileNetFormat(%q) failed", tc.format)
		}
		got, ok, err := f.parse(tc.in, now)
		switch {
		case tc.err != nil:
			if !errors.Is(err, tc.err) {
				t.Errorf("%q.parse(%q) error = %v, want %v", tc.format, tc.in, err, tc.err)
			}
		case tc.want == "":
			if ok || err != nil {
				t.Errorf("%q.parse(%q) = %v, %v, %v, want failure", tc.format, tc.in, got, ok, err)
			}
		default:
			want, _ := time.Parse(time.RFC3339Nano, tc.want)
			if !ok || err != nil || !got.Equal(want) {
				t.Errorf("%q.parse(%q) = %v, %v, %v, want %s", tc.format, tc.in, got, ok, err, tc.want)
			}
		}
	}
	f, _ := compileNetFormat("HH:mm")
	if _, _, err := f.parse("07:05", clock{}); !errors.Is(err, errDateClock) {
		t.Errorf("time-only parse without a clock: %v", err)
	}
}

func TestConvertGoLayout(t *testing.T) {
	for layout, want := range map[string]string{
		"2006-01-02T15:04:05Z07:00":      "yyyy-MM-ddTHH:mm:ss'Z'zzz",
		"Jan 2, 2006 3:04 PM":            "MMM d, yyyy h:mm tt",
		"02/01/2006 15:04":               "dd/MM/yyyy HH:mm",
		"Mon, 02 Jan 2006 15:04:05 -07":  "ddd, dd MMM yyyy HH:mm:ss zz",
		"2006-01-02 15:04:05.000 -07:00": "yyyy-MM-dd HH:mm:ssfff zzz",
	} {
		if got := convertGoLayout(layout); got != want {
			t.Errorf("convertGoLayout(%q) = %q, want %q", layout, got, want)
		}
	}
}

func TestDateFilters(t *testing.T) {
	now := clock{now: testNow, set: true}
	compile := func(source string) []releaseFilter {
		t.Helper()
		var node yaml.Node
		if err := yaml.Unmarshal([]byte(source), &node); err != nil {
			t.Fatal(err)
		}
		filters, kind := compileReleaseFilters(node.Content[0], maxReleaseFilters)
		if kind != "" {
			t.Fatalf("compile %s: %s", source, kind)
		}
		return filters
	}
	deadline := time.Now().Add(time.Minute)
	for _, tc := range []struct{ filters, in, want string }{
		{"[{name: dateparse, args: '02/01/2006 15:04'}]", " 24/12/2026 07:05 ", "Thu, 24 Dec 2026 07:05:00 +0"},
		{"[{name: timeparse, args: '02/01/2006 15:04'}]", " 2026-12-24 ", " 2026-12-24 "},
		{"[{name: dateparse, args: 'yyyy-MM-dd HH:mm'}]", "2026-12-24 07:05", "Thu, 24 Dec 2026 07:05:00 +0"},
		{"[{name: dateparse, args: 'Jan 2, 2006 3:04 PM'}]", "Dec 4, 2026 7:05 PM", "Fri, 04 Dec 2026 19:05:00 +0"},
		{"[{name: timeago}]", "2 days ago", "Tue, 22 Dec 2026 12:00:00 +0"},
		{"[{name: reltime, args: ignored}]", "90 min", "Thu, 24 Dec 2026 10:30:00 +0"},
		{"[{name: fuzzytime}]", "yesterday 10:00", "Wed, 23 Dec 2026 10:00:00 +0"},
		{"[{name: fuzzytime}]", "12:25am", "Thu, 24 Dec 2026 00:25:00 +0"},
		{"[{name: fuzzytime}]", "3:45 pM", "Thu, 24 Dec 2026 15:45:00 +0"},
		{"[{name: dateparse, args: 'htt MMM. d'}]", "7am Sep. 14", "Mon, 14 Sep 2026 07:00:00 +0"},
		{"[{name: re_replace, args: ['^Added ', '']}, {name: fuzzytime}]", "Added 2026-12-01", "Tue, 01 Dec 2026 00:00:00 +0"},
	} {
		got, err := applyReleaseFilters(compile(tc.filters), tc.in, deadline, now)
		if err != nil || got != tc.want {
			t.Errorf("%s(%q) = %q, %v, want %q", tc.filters, tc.in, got, err, tc.want)
		}
	}
	for _, tc := range []struct {
		filters, in string
		now         clock
		err         error
	}{
		{"[{name: timeago}]", "3 fortnights", now, errDateInvalid},
		{"[{name: fuzzytime}]", "Dec 24", now, errDateUnsupported},
		{"[{name: fuzzytime}]", "today", clock{}, errDateClock},
		{"[{name: dateparse, args: 'HH:mm'}]", "07:05", clock{}, errDateClock},
	} {
		if _, err := applyReleaseFilters(compile(tc.filters), tc.in, deadline, tc.now); !errors.Is(err, tc.err) {
			t.Errorf("%s(%q) error = %v, want %v", tc.filters, tc.in, err, tc.err)
		}
	}
}

func TestDateFilterCompileFailures(t *testing.T) {
	for _, tc := range []struct{ filters, kind string }{
		{"[{name: dateparse}]", "unsupported-filter"},
		{"[{name: dateparse, args: [a, b]}]", "unsupported-filter"},
		{"[{name: dateparse, args: '{{ .Config.layout }}'}]", "unsupported-filter"},
		{"[{name: dateparse, args: 'yyyy-MM-dd K'}]", "unsupported-date-layout"},
		{"[{name: dateparse, args: '2006-01-02 15:04:05.999'}]", "unsupported-date-layout"},
		{"[{name: timeago, args: {a: 1}}]", "unsupported-filter"},
		{"[{name: fuzzytime, extra: 1}]", "unsupported-filter"},
		{"[{name: diacritics, args: strip}]", "unsupported-filter"},
	} {
		var node yaml.Node
		if err := yaml.Unmarshal([]byte(tc.filters), &node); err != nil {
			t.Fatal(err)
		}
		if _, kind := compileReleaseFilters(node.Content[0], maxReleaseFilters); kind != tc.kind {
			t.Errorf("%s: kind %q, want %q", tc.filters, kind, tc.kind)
		}
	}
}

func TestDateFieldModifiers(t *testing.T) {
	// An optional date or size that throws is unset without its default, and
	// a required one throws.
	optional := releaseField{name: "date", optional: true}
	var typed typedFields
	if result, present, fate, kind := typed.convert(optional, "n/a", clock{}); present || fate != fieldKept || kind != "" || result != "" {
		t.Fatalf("optional invalid date: %q %v %v %q", result, present, fate, kind)
	}
	if _, present, fate, kind := typed.convert(releaseField{name: "size"}, ".", clock{}); present || fate != fieldThrows || kind != "" {
		t.Fatalf("required invalid size: %v %v %q", present, fate, kind)
	}
	if typed.size != nil || typed.date != nil {
		t.Fatal("failed conversions set typed fields")
	}
	if result, _, _, _ := typed.convert(releaseField{name: "date"}, "1766577600", clock{}); result != "Wed, 24 Dec 2025 12:00:00 +0" || typed.date == nil {
		t.Fatalf("date .Result %q", result)
	}
}

func TestNewClockTruncatesToTicks(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 123456789, time.FixedZone("x", 3600))
	c := newClock(&now)
	if !c.set || c.now.Location() != time.UTC || c.now.Nanosecond() != 123456700 || c.now.Hour() != 11 {
		t.Fatalf("clock %v", c.now)
	}
}
