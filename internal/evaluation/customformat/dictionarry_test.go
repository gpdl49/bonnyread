package customformat_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	_ "modernc.org/sqlite"

	"github.com/gpdl49/bonnyread/internal/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

// Pins of scripts/dictionarry-manifest.json. The test refuses data fetched
// at any other revision.
var dictionarryPins = map[string]string{
	"database-v2": "5be5a53a405c03e570f36b6c5b6a346b6a97ea57",
	"schema":      "e1c2bd73d7003f254ad135eeefbbed7b47f095b1",
	"database-v1": "5ba1f9f163fc9b2aacefe14636f07106802a52d4",
}

var dictionarryCaseID = regexp.MustCompile(`^(v1|v2)/(pattern|cf)/[^/\n]+/[0-9]+$`)

// TestDictionarry is the E1.3 lane. It reads data fetched by
// ./scripts/fetch-dictionarry from outside the worktree (D24) and logs
// identifiers and counts only, never titles or patterns.
//
//   - Every regular expression of the pinned PCD database (v2) and of the v1
//     database compiles after normalisation (PRF-098).
//   - Every v2 custom format converts and compiles for movies and for TV.
//   - The v1 pattern tests and custom-format tests pass, or are listed in
//     scripts/dictionarry-pending.json with a reason. A listed case that
//     passes fails the lane, so the list stays exact.
//   - The literal prefilter agrees with unfiltered matching for every
//     pattern on every test title (EVL-047).
func TestDictionarry(t *testing.T) {
	dir, configured := os.LookupEnv("BONNYREAD_DICTIONARRY_DIR")
	if !configured {
		t.Skip("set BONNYREAD_DICTIONARRY_DIR with ./scripts/fetch-dictionarry to run the pinned Dictionarry suite")
	}
	var pins map[string]string
	if readJSON(filepath.Join(dir, "pins.json"), &pins) != nil || len(pins) != len(dictionarryPins) {
		t.Fatal("fetched Dictionarry data has no valid pins.json")
	}
	for name, pin := range dictionarryPins {
		if pins[name] != pin {
			t.Fatalf("fetched %s is not at the pinned commit", name)
		}
	}
	var pending map[string]string
	if err := readJSON(filepath.Join("..", "..", "..", "scripts", "dictionarry-pending.json"), &pending); err != nil {
		t.Fatalf("read pending list: %v", err)
	}
	for id, reason := range pending {
		if !dictionarryCaseID.MatchString(id) || strings.TrimSpace(reason) == "" {
			t.Fatalf("invalid pending entry %q", id)
		}
	}

	lane := &lane{t: t, pending: pending, seen: map[string]bool{}}
	cache := dotnetregex.NewCache(dotnetregex.DefaultCacheSize)
	v2 := loadPCD(t, filepath.Join(dir, "schema", "ops"), filepath.Join(dir, "database-v2", "ops"))
	v1 := loadV1(t, filepath.Join(dir, "database-v1"))

	var patterns []*dotnetregex.Regex
	patterns = append(patterns, lane.compilePatterns("v2", v2.patterns, cache)...)
	patterns = append(patterns, lane.compilePatterns("v1", v1.patterns, cache)...)

	for _, kind := range []string{"movie", "tv"} {
		formats, unconverted := v2.formats(kind)
		index := customformat.Compile(formats, customformat.Options{Cache: cache})
		for _, problem := range index.Problems() {
			unconverted = append(unconverted, problem.Format)
		}
		slices.Sort(unconverted)
		for _, name := range unconverted {
			t.Errorf("v2/cf/%s does not compile for %s", name, kind)
		}
		line := fmt.Sprintf("v2 custom formats (%s): %d compiled, %d failed of %d", kind, index.Len(), len(unconverted), len(v2.names))
		lane.counts = append(lane.counts, line)
		t.Log(line)
		lane.runV2Tests(index, kind, v2.tests)
	}
	lane.counts = append(lane.counts, fmt.Sprintf("v2 custom-format tests: %d rows at the pin", len(v2.tests)))

	lane.runPatternTests(v1, cache)
	lane.runFormatTests(v1, cache)

	var titles []string
	for _, test := range v2.tests {
		titles = append(titles, test.title)
	}
	for _, format := range v1.formats {
		for _, test := range format.Tests {
			titles = append(titles, test.Input)
		}
	}
	for _, pattern := range v1.patternTests {
		for _, test := range pattern.Tests {
			titles = append(titles, test.Input)
		}
	}
	lane.comparePrefilter(patterns, titles)

	for id := range pending {
		if !lane.seen[id] {
			t.Errorf("%s is pending but no such case ran", id)
		}
	}
	lane.report()
}

type lane struct {
	t       *testing.T
	pending map[string]string
	seen    map[string]bool
	counts  []string
}

func (l *lane) outcome(id string, evaluated, agrees bool, tally *[3]int) {
	l.t.Helper()
	if err := l.tallyCase(id, evaluated, agrees, tally); err != nil {
		l.t.Error(err)
	}
}

// tallyCase counts a pending disagreement only when evaluation completed.
func (l *lane) tallyCase(id string, evaluated, agrees bool, tally *[3]int) error {
	if l.seen[id] {
		return fmt.Errorf("duplicate case %s", id)
	}
	l.seen[id] = true
	_, isPending := l.pending[id]
	switch {
	case !evaluated:
		tally[1]++
		return fmt.Errorf("%s could not be evaluated", id)
	case isPending && agrees:
		tally[0]++
		return fmt.Errorf("%s passes but is listed as pending", id)
	case isPending:
		tally[2]++
	case agrees:
		tally[0]++
	default:
		tally[1]++
		return fmt.Errorf("%s disagrees with its expectation", id)
	}
	return nil
}

func TestDictionarryOutcomeRejectsUnevaluatedPendingCase(t *testing.T) {
	const id = "v1/pattern/Invented/1"
	l := lane{t: t, pending: map[string]string{id: "synthetic disagreement"}, seen: map[string]bool{}}
	var tally [3]int
	err := l.tallyCase(id, false, false, &tally)
	if err == nil || tally != [3]int{0, 1, 0} {
		t.Fatalf("execution failure: err = %v, tally = %v", err, tally)
	}

	l.seen = map[string]bool{}
	tally = [3]int{}
	err = l.tallyCase(id, true, false, &tally)
	if err != nil || tally != [3]int{0, 0, 1} {
		t.Fatalf("evaluated disagreement: err = %v, tally = %v", err, tally)
	}
}

func (l *lane) logTally(name string, tally [3]int) {
	line := fmt.Sprintf("%s: %d passed, %d failed, %d listed as disagreements (%d total)",
		name, tally[0], tally[1], tally[2], tally[0]+tally[1]+tally[2])
	l.counts = append(l.counts, line)
	l.t.Log(line)
}

func (l *lane) report() {
	l.t.Log("Dictionarry E1.3 summary:")
	for _, line := range l.counts {
		l.t.Log("  " + line)
	}
}

func (l *lane) compilePatterns(source string, patterns map[string]string, cache *dotnetregex.Cache) []*dotnetregex.Regex {
	names := make([]string, 0, len(patterns))
	for name := range patterns {
		names = append(names, name)
	}
	slices.Sort(names)
	var compiled []*dotnetregex.Regex
	distinct := map[string]bool{}
	failed := 0
	for _, name := range names {
		distinct[patterns[name]] = true
		re, err := cache.Compile(patterns[name])
		if err != nil {
			l.t.Errorf("%s/pattern/%s does not compile", source, name)
			failed++
			continue
		}
		compiled = append(compiled, re)
	}
	line := fmt.Sprintf("%s patterns: %d compiled, %d failed of %d (%d distinct)", source, len(compiled), failed, len(names), len(distinct))
	l.counts = append(l.counts, line)
	l.t.Log(line)
	return compiled
}

// runV2Tests runs PCD custom_format_tests rows of the given kind.
func (l *lane) runV2Tests(index *customformat.Index, kind string, tests []pcdTest) {
	var tally [3]int
	for _, test := range tests {
		if (test.kind == "movie") != (kind == "movie") {
			continue
		}
		id := fmt.Sprintf("v2/cf/%s/%d", test.format, test.id)
		if kind != "movie" {
			// Series rows need a runtime TV condition-facts adapter.
			l.outcome(id, false, false, &tally)
			continue
		}
		f, err := facts.Movie(test.title, cond.Facts{}, facts.Item{})
		matched := err == nil && index.Evaluate(context.Background(), cond.NewInput(&f), false).Contains(test.format)
		l.outcome(id, err == nil, matched == test.shouldMatch, &tally)
	}
	l.logTally("v2 custom-format tests ("+kind+")", tally)
}

func (l *lane) runPatternTests(v1 *v1Database, cache *dotnetregex.Cache) {
	var tally [3]int
	for _, pattern := range v1.patternTests {
		re, compileErr := cache.Compile(pattern.Pattern)
		for _, test := range pattern.Tests {
			id := fmt.Sprintf("v1/pattern/%s/%d", pattern.Name, test.ID)
			if compileErr != nil {
				l.outcome(id, false, false, &tally)
				continue
			}
			_, matched, err := re.Match(dotnetregex.NewText(test.Input))
			l.outcome(id, err == nil, matched == test.Expected, &tally)
		}
	}
	l.logTally("v1 pattern tests", tally)
}

// runFormatTests evaluates each v1 custom-format test title through the
// runtime movie parser and the full condition engine.
func (l *lane) runFormatTests(v1 *v1Database, cache *dotnetregex.Cache) {
	var tally [3]int
	var formats []customformat.Format
	var unconverted []string
	for _, format := range v1.formats {
		converted, err := format.convert(v1.patterns)
		if err != nil {
			unconverted = append(unconverted, format.Name)
			l.t.Errorf("v1/cf/%s does not convert", format.Name)
			continue
		}
		formats = append(formats, converted)
	}
	index := customformat.Compile(formats, customformat.Options{Cache: cache})
	for _, problem := range index.Problems() {
		l.t.Errorf("v1/cf/%s does not compile", problem.Format)
	}
	line := fmt.Sprintf("v1 custom formats (movie): %d compiled, %d failed of %d",
		index.Len(), len(unconverted)+len(index.Problems()), len(v1.formats))
	l.counts = append(l.counts, line)
	l.t.Log(line)
	stale := 0
	for _, format := range v1.formats {
		for _, test := range format.Tests {
			id := fmt.Sprintf("v1/cf/%s/%d", format.Name, test.ID)
			if format.stale(test) {
				if _, listed := l.pending[id]; listed {
					l.t.Errorf("%s is stale and must not be listed as pending", id)
				}
				stale++
				continue
			}
			f, err := facts.Movie(test.Input, cond.Facts{}, facts.Item{})
			matched := err == nil && index.Evaluate(context.Background(), cond.NewInput(&f), false).Contains(format.Name)
			l.outcome(id, err == nil, matched == test.Expected, &tally)
		}
	}
	l.logTally("v1 custom-format tests", tally)
	line = fmt.Sprintf("v1 custom-format tests excluded as stale upstream: %d", stale)
	l.counts = append(l.counts, line)
	l.t.Log(line)
}

func (l *lane) comparePrefilter(patterns []*dotnetregex.Regex, titles []string) {
	filtered, comparisons, timeouts := 0, 0, 0
	for _, re := range patterns {
		if re.Literal() != "" {
			filtered++
		}
		for _, title := range titles {
			text := dotnetregex.NewText(title)
			spanA, a, errA := re.Match(text)
			spanB, b, errB := re.MatchUnfiltered(text)
			if errA != nil || errB != nil {
				timeouts++
				continue
			}
			comparisons++
			if a != b || spanA != spanB {
				l.t.Errorf("prefilter changed a result for pattern %x", re.Key())
			}
		}
	}
	if timeouts > 0 {
		l.t.Errorf("prefilter comparison was incomplete: %d comparisons timed out", timeouts)
	}
	line := fmt.Sprintf("prefilter: %d of %d patterns filtered, %d comparisons over %d titles, %d timeouts",
		filtered, len(patterns), comparisons, len(titles), timeouts)
	l.counts = append(l.counts, line)
	l.t.Log(line)
}

func readJSON(path string, out any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

// PCD (v2) loading: replay the schema and database operations into an
// in-memory SQLite database.

type pcd struct {
	patterns   map[string]string
	names      []string
	conditions []pcdCondition
	tests      []pcdTest
}

type pcdCondition struct {
	format, name, typ, arrType string
	negate, required           bool
	pattern                    sql.NullString
	value                      sql.NullString
	except                     bool
	min, max                   sql.NullFloat64
}

type pcdTest struct {
	id          int
	format      string
	title, kind string
	shouldMatch bool
}

func loadPCD(t *testing.T, dirs ...string) *pcd {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.Exec("PRAGMA foreign_keys = ON"); err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		for _, path := range opsInOrder(t, dir) {
			script, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(string(script)); err != nil {
				t.Fatalf("replay %s failed", filepath.Base(path))
			}
		}
	}
	var violations int
	rows, err := db.Query("PRAGMA foreign_key_check")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		violations++
	}
	rows.Close()
	if violations > 0 {
		t.Fatalf("replayed PCD has %d foreign key violations", violations)
	}

	out := &pcd{patterns: map[string]string{}}
	query(t, db, "SELECT name, pattern FROM regular_expressions", func(r *sql.Rows) error {
		var name, pattern string
		err := r.Scan(&name, &pattern)
		out.patterns[name] = pattern
		return err
	})
	query(t, db, "SELECT name FROM custom_formats ORDER BY name", func(r *sql.Rows) error {
		var name string
		err := r.Scan(&name)
		out.names = append(out.names, name)
		return err
	})
	query(t, db, `
		SELECT c.custom_format_name, c.name, c.type, c.arr_type, c.negate, c.required,
		       r.pattern,
		       COALESCE(s.source, res.resolution, q.quality_modifier, rt.release_type, l.language_name, f.flag),
		       COALESCE(l.except_language, 0),
		       COALESCE(sz.min_bytes, y.min_year), COALESCE(sz.max_bytes, y.max_year)
		FROM custom_format_conditions c
		LEFT JOIN condition_patterns p ON p.custom_format_name = c.custom_format_name AND p.condition_name = c.name
		LEFT JOIN regular_expressions r ON r.name = p.regular_expression_name
		LEFT JOIN condition_sources s ON s.custom_format_name = c.custom_format_name AND s.condition_name = c.name
		LEFT JOIN condition_resolutions res ON res.custom_format_name = c.custom_format_name AND res.condition_name = c.name
		LEFT JOIN condition_quality_modifiers q ON q.custom_format_name = c.custom_format_name AND q.condition_name = c.name
		LEFT JOIN condition_release_types rt ON rt.custom_format_name = c.custom_format_name AND rt.condition_name = c.name
		LEFT JOIN condition_languages l ON l.custom_format_name = c.custom_format_name AND l.condition_name = c.name
		LEFT JOIN condition_indexer_flags f ON f.custom_format_name = c.custom_format_name AND f.condition_name = c.name
		LEFT JOIN condition_sizes sz ON sz.custom_format_name = c.custom_format_name AND sz.condition_name = c.name
		LEFT JOIN condition_years y ON y.custom_format_name = c.custom_format_name AND y.condition_name = c.name
		ORDER BY c.custom_format_name, c.id`, func(r *sql.Rows) error {
		var c pcdCondition
		err := r.Scan(&c.format, &c.name, &c.typ, &c.arrType, &c.negate, &c.required, &c.pattern, &c.value, &c.except, &c.min, &c.max)
		out.conditions = append(out.conditions, c)
		return err
	})
	query(t, db, "SELECT id, custom_format_name, title, type, should_match FROM custom_format_tests ORDER BY id", func(r *sql.Rows) error {
		var test pcdTest
		var should int
		err := r.Scan(&test.id, &test.format, &test.title, &test.kind, &should)
		if err == nil && (should != 0 && should != 1 || test.kind != "movie" && test.kind != "series") {
			err = fmt.Errorf("custom_format_tests row %d has an invalid type or should_match", test.id)
		}
		test.shouldMatch = should == 1
		out.tests = append(out.tests, test)
		return err
	})
	return out
}

// opsInOrder sorts operation files by numeric prefix, then unprefixed files
// by name, as Profilarr replays them.
func opsInOrder(t *testing.T, dir string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.sql"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no operations in %s", filepath.Base(dir))
	}
	prefix := func(path string) (int, bool) {
		head, _, _ := strings.Cut(filepath.Base(path), ".")
		n, err := strconv.Atoi(head)
		return n, err == nil
	}
	sort.SliceStable(paths, func(i, j int) bool {
		a, aok := prefix(paths[i])
		b, bok := prefix(paths[j])
		switch {
		case aok && bok:
			return a < b
		case aok != bok:
			return aok
		default:
			return paths[i] < paths[j]
		}
	})
	return paths
}

func query(t *testing.T, db *sql.DB, statement string, scan func(*sql.Rows) error) {
	t.Helper()
	rows, err := db.Query(statement)
	if err != nil {
		t.Fatalf("query PCD: %v", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			t.Fatalf("scan PCD: %v", err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
}

// formats converts the PCD conditions that the Arr of kind would receive:
// Profilarr's filterConditionsForArrType maps radarr to movie and sonarr to
// TV, drops quality_modifier for Sonarr and release_type for Radarr. How
// bonnyread resolves arr_type is open (OPN-059); this conversion is the
// lane's, not the profile store's.
func (p *pcd) formats(kind string) ([]customformat.Format, []string) {
	arr := map[string]string{"movie": "radarr", "tv": "sonarr"}[kind]
	byName := map[string]*customformat.Format{}
	for _, name := range p.names {
		byName[name] = &customformat.Format{Name: name}
	}
	failed := map[string]bool{}
	for _, c := range p.conditions {
		if c.arrType != "all" && c.arrType != arr ||
			c.typ == "quality_modifier" && arr == "sonarr" || c.typ == "release_type" && arr == "radarr" {
			continue
		}
		converted, err := convertPCD(c)
		if err != nil {
			failed[c.format] = true
			continue
		}
		format := byName[c.format]
		format.Conditions = append(format.Conditions, converted)
	}
	var formats []customformat.Format
	var unconverted []string
	for _, name := range p.names {
		if failed[name] {
			unconverted = append(unconverted, name)
			continue
		}
		formats = append(formats, *byName[name])
	}
	return formats, unconverted
}

func convertPCD(c pcdCondition) (cond.Condition, error) {
	out := cond.Condition{Name: c.name, Type: cond.Type(c.typ), Negate: c.negate, Required: c.required}
	switch c.typ {
	case "release_title", "release_group", "edition":
		if !c.pattern.Valid {
			return out, fmt.Errorf("no pattern")
		}
		out.Patterns = []string{c.pattern.String}
	case "source", "resolution", "quality_modifier", "release_type", "indexer_flag":
		out.Values = []string{c.value.String}
	case "language":
		code, ok := languageCode(c.value.String)
		if !ok {
			return out, fmt.Errorf("unknown language")
		}
		out.Values, out.Except = []string{code}, c.except
	case "size", "year":
		if c.min.Valid {
			out.Min = &c.min.Float64
		}
		if c.max.Valid {
			out.Max = &c.max.Float64
		}
	default:
		return out, fmt.Errorf("unknown condition type")
	}
	return out, nil
}

// languageCode maps PCD language names (Dictionarry schema
// ops/1.languages.sql) to the ISO 639 codes of EVL-035.
func languageCode(name string) (string, bool) {
	codes := map[string]string{
		"original": "original", "any": "any", "unknown": "Unknown",
		"english": "en", "french": "fr", "spanish": "es", "german": "de", "italian": "it",
		"danish": "da", "dutch": "nl", "japanese": "ja", "icelandic": "is", "chinese": "zh",
		"russian": "ru", "polish": "pl", "vietnamese": "vi", "swedish": "sv", "norwegian": "no",
		"finnish": "fi", "turkish": "tr", "portuguese": "pt", "flemish": "nl-BE", "greek": "el",
		"korean": "ko", "hungarian": "hu", "hebrew": "he", "lithuanian": "lt", "czech": "cs",
		"hindi": "hi", "romanian": "ro", "thai": "th", "bulgarian": "bg", "portuguese (brazil)": "pt-BR",
		"arabic": "ar", "ukrainian": "uk", "persian": "fa", "bengali": "bn", "slovak": "sk",
		"latvian": "lv", "spanish (latino)": "es-419", "catalan": "ca", "croatian": "hr",
		"serbian": "sr", "bosnian": "bs", "estonian": "et", "tamil": "ta", "indonesian": "id",
		"telugu": "te", "macedonian": "mk", "slovenian": "sl", "malayalam": "ml", "kannada": "kn",
		"albanian": "sq", "afrikaans": "af", "marathi": "mr", "tagalog": "tl", "urdu": "ur",
		"romansh": "rm", "mongolian": "mn", "georgian": "ka", "azerbaijani": "az", "uzbek": "uz",
		"malay": "ms",
	}
	code, ok := codes[strings.ToLower(name)]
	return code, ok
}

// v1 (YAML) loading.

type v1Database struct {
	patterns     map[string]string // name → pattern
	patternTests []v1Pattern       // patterns with tests, by name
	formats      []v1Format        // by name
}

type v1Pattern struct {
	Name        string
	Pattern     string
	Description string
	Tags        []string
	Tests       []v1Test
}

type v1Test struct {
	ID               int
	Input            string
	Expected         bool
	Passes           bool
	LastRun          string `yaml:"lastRun"`
	MatchSpan        any    `yaml:"matchSpan"`
	MatchedContent   any    `yaml:"matchedContent"`
	MatchedGroups    any    `yaml:"matchedGroups"`
	ConditionResults []struct {
		Name     string
		Type     string
		Pattern  string
		Matches  bool
		Negate   bool
		Required bool
	} `yaml:"conditionResults"`
}

// stale reports a v1 custom-format test recorded against conditions the
// format no longer has: its recorded condition results name a condition
// (by name and type) that is absent. Its expectation describes another
// format version, so the lane excludes it and counts it.
func (f v1Format) stale(test v1Test) bool {
	for _, recorded := range test.ConditionResults {
		if !slices.ContainsFunc(f.Conditions, func(c v1Condition) bool {
			return c.Name == recorded.Name && c.Type == recorded.Type
		}) {
			return true
		}
	}
	return false
}

type v1Format struct {
	Name        string
	Description string
	Tags        []string
	Conditions  []v1Condition
	Tests       []v1Test
}

type v1Condition struct {
	Name            string
	Type            string
	Negate          bool
	Required        bool
	Pattern         string
	Source          string
	Resolution      string
	Language        string
	ExceptLanguage  bool   `yaml:"exceptLanguage"`
	Flag            string `yaml:"flag"`
	QualityModifier string `yaml:"qualityModifier"`
	ReleaseType     string `yaml:"releaseType"`
}

func loadV1(t *testing.T, dir string) *v1Database {
	t.Helper()
	out := &v1Database{patterns: map[string]string{}}
	for _, path := range yamlFiles(t, filepath.Join(dir, "regex_patterns")) {
		var pattern v1Pattern
		decodeYAML(t, path, &pattern)
		if pattern.Name == "" || out.patterns[pattern.Name] != "" {
			t.Fatalf("invalid or duplicate v1 pattern in %s", filepath.Base(path))
		}
		out.patterns[pattern.Name] = pattern.Pattern
		if len(pattern.Tests) > 0 {
			out.patternTests = append(out.patternTests, pattern)
		}
	}
	for _, path := range yamlFiles(t, filepath.Join(dir, "custom_formats")) {
		var format v1Format
		decodeYAML(t, path, &format)
		if format.Name == "" {
			t.Fatalf("v1 custom format without a name in %s", filepath.Base(path))
		}
		out.formats = append(out.formats, format)
	}
	slices.SortFunc(out.patternTests, func(a, b v1Pattern) int { return strings.Compare(a.Name, b.Name) })
	slices.SortFunc(out.formats, func(a, b v1Format) int { return strings.Compare(a.Name, b.Name) })
	return out
}

func yamlFiles(t *testing.T, dir string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.yml"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("no YAML files in %s", filepath.Base(dir))
	}
	return paths
}

func decodeYAML(t *testing.T, path string, out any) {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	decoder := yaml.NewDecoder(file)
	decoder.KnownFields(true)
	if err := decoder.Decode(out); err != nil {
		t.Fatalf("decode %s: unexpected structure", filepath.Base(path))
	}
}

// convert maps a v1 custom format onto conditions. v1 conditions name a
// regex pattern by its file's name.
func (f v1Format) convert(patterns map[string]string) (customformat.Format, error) {
	out := customformat.Format{Name: f.Name}
	for _, c := range f.Conditions {
		converted := cond.Condition{Name: c.Name, Type: cond.Type(c.Type), Negate: c.Negate, Required: c.Required}
		switch c.Type {
		case "release_title", "release_group", "edition":
			pattern, ok := patterns[c.Pattern]
			if !ok {
				return out, fmt.Errorf("unknown pattern")
			}
			converted.Patterns = []string{pattern}
		case "source":
			converted.Values = []string{c.Source}
		case "resolution":
			converted.Values = []string{c.Resolution}
		case "quality_modifier":
			converted.Values = []string{c.QualityModifier}
		case "release_type":
			converted.Values = []string{c.ReleaseType}
		case "indexer_flag":
			converted.Values = []string{c.Flag}
		case "language":
			code, ok := languageCode(c.Language)
			if !ok {
				return out, fmt.Errorf("unknown language")
			}
			converted.Values, converted.Except = []string{code}, c.ExceptLanguage
		default:
			return out, fmt.Errorf("unknown condition type")
		}
		out.Conditions = append(out.Conditions, converted)
	}
	return out, nil
}
