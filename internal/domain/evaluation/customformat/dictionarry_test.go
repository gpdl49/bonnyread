package customformat_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/cond"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/customformat"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/dotnetregex"
)

// PCD (v2) loading: replay the schema and database operations into an
// in-memory SQLite database.

type pcd struct {
	patterns    map[string]string
	formatsByID []pcdFormat
	conditions  []pcdCondition
	releases    []pcdRelease
	patternIDs  map[string]int
}

type pcdCondition struct {
	format, name, typ, arrType string
	negate, required           bool
	patternName, pattern       sql.NullString
	value                      sql.NullString
	except                     bool
	min, max                   sql.NullFloat64
}

type pcdRelease struct {
	ID        int      `json:"id"`
	TMDbID    int      `json:"tmdbId"`
	Title     string   `json:"title"`
	Kind      string   `json:"type"`
	Languages []string `json:"languages"`
}

type pcdFormat struct {
	ID         int              `json:"id"`
	Name       string           `json:"name"`
	Conditions []map[string]any `json:"conditions"`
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
	if err := rows.Err(); err != nil {
		t.Fatal("could not check PCD foreign keys")
	}
	rows.Close()
	if violations > 0 {
		t.Fatalf("replayed PCD has %d foreign key violations", violations)
	}

	out := &pcd{patterns: map[string]string{}, patternIDs: map[string]int{}}
	query(t, db, "SELECT id, name, pattern FROM regular_expressions", func(r *sql.Rows) error {
		var name, pattern string
		var id int
		err := r.Scan(&id, &name, &pattern)
		out.patternIDs[name] = id
		out.patterns[name] = pattern
		return err
	})
	formats := map[string]int{}
	query(t, db, "SELECT id, name FROM custom_formats ORDER BY id", func(r *sql.Rows) error {
		format := pcdFormat{Conditions: []map[string]any{}}
		if err := r.Scan(&format.ID, &format.Name); err != nil {
			return err
		}
		formats[format.Name] = len(out.formatsByID)
		out.formatsByID = append(out.formatsByID, format)
		return nil
	})
	query(t, db, `
		SELECT c.custom_format_name, c.name, c.type, c.arr_type, c.negate, c.required,
		       r.name, r.pattern,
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
		err := r.Scan(&c.format, &c.name, &c.typ, &c.arrType, &c.negate, &c.required, &c.patternName, &c.pattern, &c.value, &c.except, &c.min, &c.max)
		out.conditions = append(out.conditions, c)
		data := map[string]any{"name": c.name, "type": c.typ, "arrType": c.arrType, "negate": c.negate, "required": c.required}
		switch c.typ {
		case "release_title", "release_group", "edition":
			data["patterns"] = []map[string]string{{"name": c.patternName.String, "pattern": c.pattern.String}}
		case "language":
			data["languages"] = []map[string]any{{"name": c.value.String, "except": c.except}}
		case "source", "resolution", "quality_modifier", "release_type", "indexer_flag":
			field := map[string]string{"source": "sources", "resolution": "resolutions", "quality_modifier": "qualityModifiers", "release_type": "releaseTypes", "indexer_flag": "indexerFlags"}[c.typ]
			data[field] = []string{c.value.String}
		case "size", "year":
			// Size has no input in the pinned entity evaluator. The current
			// pin has neither a size nor a year condition.
			return fmt.Errorf("unexpected %s condition at pin", c.typ)
		}
		i := formats[c.format]
		out.formatsByID[i].Conditions = append(out.formatsByID[i].Conditions, data)
		return err
	})
	query(t, db, "SELECT id, entity_tmdb_id, title, entity_type, languages FROM test_releases ORDER BY id", func(r *sql.Rows) error {
		var release pcdRelease
		var languages string
		if err := r.Scan(&release.ID, &release.TMDbID, &release.Title, &release.Kind, &languages); err != nil {
			return err
		}
		if err := json.Unmarshal([]byte(languages), &release.Languages); err != nil {
			return fmt.Errorf("invalid language list for release %d", release.ID)
		}
		out.releases = append(out.releases, release)
		return nil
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
	for _, row := range p.formatsByID {
		name := row.Name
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
	for _, row := range p.formatsByID {
		name := row.Name
		if failed[name] {
			unconverted = append(unconverted, name)
			continue
		}
		if len(byName[name].Conditions) > 0 {
			formats = append(formats, *byName[name])
		}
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

// TestDictionarry compares the two engines without writing release titles or
// patterns to logs. The runner supplies verified, disposable sources (D24).
func TestDictionarry(t *testing.T) {
	dir, configured := os.LookupEnv("BONNYREAD_DICTIONARRY_DIR")
	if !configured {
		t.Skip("run ./scripts/run-dictionarry to compare against pinned Profilarr")
	}
	pins := map[string]string{
		"database-v2": "09ab7b574e64b7ccc297a9207b9082042f798576",
		"schema":      "e1c2bd73d7003f254ad135eeefbbed7b47f095b1",
		"profilarr":   "0583ee157985e8d69cb05f6047a3c4dda9f03b33",
	}
	var fetched map[string]string
	loadDictionarryJSON(t, filepath.Join(dir, "pins.json"), &fetched)
	if !maps.Equal(fetched, pins) {
		t.Fatal("oracle inputs are not at the pinned revisions")
	}
	data := loadPCD(t, filepath.Join(dir, "schema", "ops"), filepath.Join(dir, "database-v2", "ops"))
	if len(data.releases) != 1734 || len(data.formatsByID) != 256 || len(data.patterns) != 667 {
		t.Fatal("unexpected sample, format or pattern count at pin")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	cache := dotnetregex.NewCache(dotnetregex.DefaultCacheSize)
	var patterns []*dotnetregex.Regex
	var oraclePatterns [][2]string
	for _, name := range slices.Sorted(maps.Keys(data.patterns)) {
		id := strconv.Itoa(data.patternIDs[name])
		pattern := data.patterns[name]
		re, err := cache.Compile(pattern)
		if err != nil {
			t.Fatalf("pattern %s failed Bonnyread compilation", id)
		}
		patterns = append(patterns, re)
		oraclePatterns = append(oraclePatterns, [2]string{id, pattern})
	}
	t.Logf("Bonnyread compiled %d patterns", len(patterns))
	oracle := runProfilarr(t, ctx, dir, data, oraclePatterns)
	indexes := map[string]*customformat.Index{}
	conditions := map[string]map[string][]cond.Condition{}
	for _, kind := range []string{"movie", "tv"} {
		formats, unconverted := data.formats(kind)
		if len(unconverted) != 0 {
			t.Fatalf("%s: %d formats failed conversion", kind, len(unconverted))
		}
		index := customformat.Compile(formats, customformat.Options{Cache: cache})
		if len(index.Problems()) != 0 {
			t.Fatalf("%s: %d formats failed compilation", kind, len(index.Problems()))
		}
		flags := 0
		for _, format := range formats {
			if slices.ContainsFunc(format.Conditions, func(c cond.Condition) bool { return c.Type == cond.IndexerFlag }) {
				flags++
			}
		}
		t.Logf("%s: %d applicable formats compiled, %d without applicable conditions, %d flag formats tested without flags", kind, index.Len(), len(data.formatsByID)-index.Len(), flags)
		indexes[kind] = index
		conditions[kind] = make(map[string][]cond.Condition, len(formats))
		for _, format := range formats {
			conditions[kind][format.Name] = format.Conditions
		}
	}
	var listed struct {
		MissingMovieTitle map[int]bool
		Differences       map[string][][4]json.RawMessage
	}
	loadDictionarryJSON(t, filepath.Join("..", "..", "..", "..", "scripts", "dictionarry-differences.json"), &listed)
	expected := map[[2]int]dictionarryDifference{}
	for cause, pairs := range listed.Differences {
		for _, pair := range pairs {
			var id [2]int
			var signature dictionarryDifference
			if json.Unmarshal(pair[0], &id[0]) != nil || json.Unmarshal(pair[1], &id[1]) != nil ||
				json.Unmarshal(pair[2], &signature.Bonnyread) != nil || json.Unmarshal(pair[3], &signature.Profilarr) != nil ||
				id[0] <= 0 || id[1] <= 0 || signature.Bonnyread == signature.Profilarr || expected[id].Cause != "" {
				t.Fatal("invalid or duplicate listed disagreement")
			}
			signature.Cause = cause
			expected[id] = signature
		}
	}

	var matrix [2][2]int
	var incompleteMovies, parsedByBonnyread, noLanguages, seriesReleases int
	causes := map[string]int{}
	for i, release := range data.releases {
		row := oracle[i]
		if row.ID != release.ID {
			t.Fatalf("oracle result missing for release %d", release.ID)
		}
		f, kind, hasMovieTitle := releaseFacts(t, release, row.OriginalLanguage)
		if kind == "tv" {
			seriesReleases++
		}
		bonnyreadMissing, recorded := listed.MissingMovieTitle[release.ID]
		if recorded != row.MissingMovieTitle || (recorded && bonnyreadMissing == hasMovieTitle) {
			t.Errorf("movie-title parse list changed for release %d", release.ID)
		}
		delete(listed.MissingMovieTitle, release.ID)
		if row.MissingMovieTitle {
			incompleteMovies++
			if hasMovieTitle {
				parsedByBonnyread++
			}
		}
		if len(release.Languages) == 0 {
			noLanguages++
		}
		in := cond.NewInput(&f)
		in.OnPatternTimeout = func() { t.Fatalf("Bonnyread regex timed out for release %d", release.ID) }
		result := indexes[kind].Evaluate(ctx, in, true)
		goTraces := map[string]customformat.Trace{}
		for _, trace := range result.Traces {
			goTraces[trace.Format] = trace
		}

		if ctx.Err() != nil {
			t.Fatal("comparison deadline exceeded")
		}
		prof := make(map[int]bool, len(row.Matched))
		for _, id := range row.Matched {
			prof[id] = true
		}
		for _, format := range data.formatsByID {
			a, b := result.Contains(format.Name), prof[format.ID]
			ai, bi := 0, 0
			if a {
				ai = 1
			}
			if b {
				bi = 1
			}
			matrix[ai][bi]++
			verifyOriginalLanguage(t, release, format.ID, row.OriginalLanguage, a, b)
			id := [2]int{release.ID, format.ID}
			want, listed := expected[id]
			if a == b {
				if listed {
					t.Errorf("listed disagreement disappeared: release=%d format=%d", release.ID, format.ID)
				}
			} else {
				cause := differenceCause(t, ctx, release, format, row, f, goTraces[format.Name], conditions[kind][format.Name], b)
				if !listed || want != (dictionarryDifference{Cause: cause, Bonnyread: a, Profilarr: b}) {
					t.Errorf("unexpected disagreement: release=%d format=%d Bonnyread=%t Profilarr=%t cause=%s",
						release.ID, format.ID, a, b, cause)
				}
				causes[cause]++
			}
			delete(expected, id)
		}
	}
	for id := range listed.MissingMovieTitle {
		t.Errorf("listed movie release %d was not evaluated", id)
	}
	for id := range expected {
		t.Errorf("listed pair release=%d format=%d was not evaluated", id[0], id[1])
	}
	for _, cause := range slices.Sorted(maps.Keys(causes)) {
		t.Logf("%s: %d", cause, causes[cause])
	}
	if seriesReleases != 443 {
		t.Fatalf("expected 443 series releases at the pin, got %d", seriesReleases)
	}
	t.Logf("TV runtime and format tester agree on facts for %d releases", seriesReleases)
	t.Logf("Profilarr missing movie title: %d, Bonnyread parsed %d of them; no declared languages: %d",
		incompleteMovies, parsedByBonnyread, noLanguages)

	t.Logf("%d comparisons: both positive %d, Bonnyread only %d, Profilarr only %d, both negative %d", len(data.releases)*len(data.formatsByID), matrix[1][1], matrix[1][0], matrix[0][1], matrix[0][0])
	comparePrefilter(t, patterns, data.releases)
}

func releaseFacts(t *testing.T, release pcdRelease, original string) (cond.Facts, string, bool) {
	t.Helper()
	// Profilarr's evaluator has no indexer flag or size inputs. Give
	// Bonnyread a known empty flag set with neutral download/upload factors.
	languages := make([]string, 0, len(release.Languages))
	for _, language := range release.Languages {
		code, ok := languageCode(language)
		if !ok {
			t.Fatalf("unsupported language on release %d", release.ID)
		}
		languages = append(languages, code)
	}
	base := cond.Facts{Languages: cond.Is(languages), IndexerFlags: cond.Is(cond.IndexerFlags{DownloadFactor: 1, UploadFactor: 1})}
	code, ok := languageCode(original)
	if !ok {
		t.Fatalf("unsupported original language on release %d", release.ID)
	}
	item := facts.Item{OriginalLanguage: code}
	var f cond.Facts
	var err error
	kind := "movie"
	hasMovieTitle := false
	if release.Kind == "movie" {
		var parsed releaseparser.MovieRelease
		parsed, err = arr.Engine{}.ParseMovie(release.Title)
		f = facts.FromMovie(release.Title, parsed, base, item)
		hasMovieTitle = !parsed.Rejected && parsed.Title != ""
	} else {
		kind = "tv"
		f, err = facts.TV(arr.Engine{}, release.Title, base, item)
		// Exercise the real incumbent entry point on every sample, including
		// titles whose numbering a search target would reject. Use its
		// attributes for the oracle comparison after supplying the declared
		// language and flag facts of this release.
		incumbent := evaluate.NewIncumbent(arr.Engine{}, "tv", evaluate.InFlight, strconv.Itoa(release.ID), release.Title, time.Time{}, item)
		current := incumbent.Facts
		current.IndexerFlags = base.IndexerFlags
		if len(languages) > 0 {
			current.Languages, f.Languages = base.Languages, base.Languages
		}
		if !reflect.DeepEqual(current, f) || incumbent.Quality.Quality != f.Quality.Value || incumbent.Group != f.ReleaseGroup.Value {
			t.Fatalf("TV runtime and format tester disagree for release %d", release.ID)
		}
		f = current
	}
	if err != nil {
		t.Fatalf("Bonnyread parser failed on release %d", release.ID)
	}
	// Profilarr takes a declared "Unknown" literally. Bonnyread replaces it
	// with the original language (EVL-029, TestVideoPolicyFacts), so give both
	// condition engines the same declared languages.
	if len(languages) > 0 {
		f.Languages = base.Languages
	}
	return f, kind, hasMovieTitle
}

type dictionarryDifference struct {
	Cause                string
	Bonnyread, Profilarr bool
}

type profilarrResult struct {
	ID                int
	MissingMovieTitle bool
	Matched           []int
	OriginalLanguage  string
	Fields            struct {
		Source, Resolution, Modifier, ReleaseGroup string
	}
	Traces map[int]string
}

// The route receives the declared languages and adds its Original token
// only when the declared list contains the item's original language. These
// three PCD formats also have independent expectations, so the bilingual
// exception cannot mask an unexpected change to either engine.
func verifyOriginalLanguage(t *testing.T, release pcdRelease, formatID int, original string, bonnyread, profilarr bool) {
	t.Helper()
	if len(release.Languages) == 0 {
		return
	}
	hasOriginal := slices.Contains(release.Languages, original)
	hasOther := slices.ContainsFunc(release.Languages, func(name string) bool { return name != original })
	wantBonnyread, wantProfilarr := false, false
	switch formatID {
	case 254:
		wantBonnyread, wantProfilarr = !hasOriginal, !hasOriginal
	case 255:
		wantBonnyread, wantProfilarr = hasOther, !hasOriginal
	case 257:
		wantBonnyread = !hasOriginal && !slices.Contains(release.Languages, "English")
		wantProfilarr = wantBonnyread
	default:
		return
	}
	if bonnyread != wantBonnyread || profilarr != wantProfilarr {
		t.Errorf("Original language prediction failed for release=%d format=%d", release.ID, formatID)
	}
}

// Confirm the differing condition type and, for parser disagreements,
// change just that fact and run the same Bonnyread condition set again.
func differenceCause(t *testing.T, ctx context.Context, release pcdRelease, format pcdFormat,
	row profilarrResult, f cond.Facts, trace customformat.Trace, conditions []cond.Condition, profilarr bool,
) string {
	t.Helper()
	passes := row.Traces[format.ID]
	if len(passes) != len(conditions) || len(conditions) == 0 {
		return "unverified"
	}
	byName := make(map[string]bool, len(conditions))
	for i, c := range conditions {
		byName[c.Name] = passes[i] == '1'
	}
	var axes []cond.Type
	for _, group := range trace.Groups {
		for _, check := range group.Checks {
			if (check.Outcome == cond.Pass) != byName[check.Name] {
				axes = append(axes, group.Type)
				break
			}
		}
	}
	if len(axes) != 1 {
		return "unverified"
	}
	cause := ""
	switch {
	case axes[0] == cond.Language && format.ID == 255 && slices.Contains(release.Languages, row.OriginalLanguage):
		// The independent prediction checks the other required language
		// and the direction of the disagreement.
		return "except-original-in-multilingual-release"
	case axes[0] == cond.Resolution && release.Kind == "movie" && f.Resolution.Value == "1080p":
		switch {
		case f.QualityModifier.Value == "brdisk" && row.Fields.Modifier == "BR-DISK" &&
			(row.Fields.Resolution == "2160p" || row.Fields.Resolution == "unknown"):
			cause = "radarr-disc-resolution"
		case f.QualityModifier.Value == "remux" && row.Fields.Modifier == "Remux" && row.Fields.Resolution == "720p":
			cause = "radarr-remux-resolution"
		}
		f.Resolution = cond.Is(row.Fields.Resolution)
	case axes[0] == cond.Source && release.Kind == "movie" && f.Source.Value == "web_dl" && row.Fields.Source == "Television":
		cause = "radarr-last-source"
		f.Source = cond.Is("television")
	case axes[0] == cond.ReleaseGroup && release.Kind == "series" && f.ReleaseGroup.Value != row.Fields.ReleaseGroup:
		cause = "sonarr-release-group"
		f.ReleaseGroup = cond.Is(row.Fields.ReleaseGroup)
	}
	if cause == "" {
		return "unverified"
	}
	set, err := cond.Compile(conditions, nil)
	if err != nil {
		t.Fatalf("could not recompile format %d", format.ID)
	}
	in := cond.NewInput(&f)
	in.OnPatternTimeout = func() { t.Fatalf("Bonnyread regex timed out for release %d", release.ID) }
	if set.Evaluate(ctx, in, true).Matched() != profilarr {
		return "unverified"
	}
	return cause
}

func runProfilarr(t *testing.T, ctx context.Context, dir string, data *pcd, patterns [][2]string) []profilarrResult {
	t.Helper()
	input, err := json.Marshal(map[string]any{"releases": data.releases, "formats": data.formatsByID, "patterns": patterns})
	if err != nil {
		t.Fatal("could not encode oracle request")
	}
	oracle := filepath.Join(dir, "oracle")
	cmd := exec.CommandContext(ctx, "node", "--experimental-transform-types", filepath.Join(oracle, "driver.mjs"),
		filepath.Join(dir, "profilarr"), "dotnet", filepath.Join(oracle, "bin", "Release", "net8.0", "Oracle.dll"))
	cmd.Stdin = bytes.NewReader(input)
	output, err := cmd.Output()
	if err != nil {
		var result struct{ Failure string }
		_ = json.Unmarshal(output, &result)
		if result.Failure == "regex timeout" {
			t.Fatal("Profilarr regex timeout after three attempts")
		}
		if (result.Failure == "entity evaluation" || result.Failure == "batch pattern matching") || regexp.MustCompile(`^(pattern|release) [0-9]+( validation)?$`).MatchString(result.Failure) {
			t.Fatalf("Profilarr failed during %s", result.Failure)
		}
		t.Fatal("Profilarr driver failed")
	}
	var results []profilarrResult
	if json.Unmarshal(output, &results) != nil || len(results) != len(data.releases) {
		t.Fatal("invalid or incomplete Profilarr response")
	}
	return results
}

func loadDictionarryJSON(t *testing.T, path string, out any) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, out) != nil {
		t.Fatalf("could not read %s", filepath.Base(path))
	}
}

func comparePrefilter(t *testing.T, patterns []*dotnetregex.Regex, releases []pcdRelease) {
	filtered := 0
	for _, re := range patterns {
		if re.Literal() != "" {
			filtered++
		}
		for _, release := range releases {
			text := dotnetregex.NewText(release.Title)
			spanA, a, errA := re.Match(text)
			spanB, b, errB := re.MatchUnfiltered(text)
			if errA != nil || errB != nil {
				t.Fatalf("prefilter comparison timed out: pattern %x, release %d", re.Key(), release.ID)
			}
			if a != b || spanA != spanB {
				t.Errorf("prefilter changed result: pattern %x, release %d", re.Key(), release.ID)
			}
		}
	}
	t.Logf("prefilter: %d of %d patterns filtered, %d comparisons over %d releases", filtered, len(patterns), len(patterns)*len(releases), len(releases))
}
