// Command eval compares parser projections on Bonnyread's validated corpora.
// Candidate dependencies live in this isolated module.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/contracttest"
	"github.com/moistari/rls"
)

var runtimeProjection = contracttest.Projection{Engine: arr.Engine{}}

func main() {
	directory := flag.String("corpus", "../../../../testdata/release-parser", "directory containing provenance.json, movie.json and tv.json")
	provenancePath := flag.String("provenance", "", "explicit provenance file (requires -files)")
	files := flag.String("files", "", "comma-separated corpus paths (requires -provenance)")
	details := flag.Bool("details", false, "include per-case findings in private output")
	agreement := flag.Bool("agreement", false, "report OPN-019 per-axis attribute agreement of stock rls and the runtime parsers")
	arrExport := flag.String("arr-export", "", "with -agreement, a private export directory holding the pinned sonarr-tv.json and radarr-movie.json")
	manifest := flag.String("manifest", "../../../../scripts/parser-corpora-manifest.json", "with -arr-export, the manifest that pins the export digests")
	flag.Parse()

	if *agreement {
		if *provenancePath != "" || *files != "" || *details {
			log.Fatal("-agreement does not take -provenance, -files or -details")
		}
		inputs := syntheticInputs(*directory)
		if *arrExport != "" {
			arr, err := arrInputs(*directory, *arrExport, *manifest)
			if err != nil {
				log.Fatal(err)
			}
			inputs = append(inputs, arr...)
		}
		if err := runAgreement(runtimeProjection, inputs, os.Stdout); err != nil {
			log.Fatal(err)
		}
		return
	} else if *arrExport != "" {
		log.Fatal("-arr-export requires -agreement")
	}

	paths := []string{filepath.Join(*directory, "movie.json"), filepath.Join(*directory, "tv.json")}
	if *provenancePath == "" && *files == "" {
		*provenancePath = filepath.Join(*directory, "provenance.json")
	} else if *provenancePath == "" || *files == "" {
		log.Fatal("-provenance and -files must be supplied together")
	} else {
		paths = strings.Split(*files, ",")
	}
	if err := runFiles(*provenancePath, paths, *details, os.Stdout); err != nil {
		log.Fatal(err)
	}
}

// candidate scores corpora of one kind. The three D8 candidates are frozen
// and score TV corpora only. Movie corpora are scored by the runtime parser
// through runtimeProjection.MovieFacts, the only maintained movie parser.
// Revision d8d47d09a6bbb042828b96645ee4413b0e2ec3d5 is the last to score
// movie corpora with the D8 candidates. It reproduces the recorded D8
// movie aggregates in testdata/release-parser/arr-results.json.
type candidate struct {
	name, engine, kind string
	parse              releaseparser.ParseFunc
	patterns           []patternCoverage
}

type engineReport struct {
	Implementation       string            `json:"implementation"`
	Engine               string            `json:"engine"`
	CascadeRules         *int              `json:"cascade_rules,omitempty"`
	RE2CompilesUnchanged *int              `json:"re2_compiles_unchanged,omitempty"`
	NeedsRegexp2         *int              `json:"needs_regexp2,omitempty"`
	Patterns             []patternCoverage `json:"patterns,omitempty"`
}

type evaluation struct {
	GoVersion        string         `json:"go_version"`
	Platform         string         `json:"platform"`
	GOMAXPROCS       int            `json:"gomaxprocs"`
	WarmupPasses     int            `json:"warmup_passes"`
	TimedPasses      int            `json:"timed_passes"`
	ProvenanceSHA256 string         `json:"provenance_sha256"`
	Engines          []engineReport `json:"engines"`
	Corpora          []corpusReport `json:"corpora"`
}

type corpusReport struct {
	ID              string                 `json:"id"`
	Kind            string                 `json:"kind"`
	Cases           int                    `json:"cases"`
	SHA256          string                 `json:"sha256"`
	Implementations []implementationReport `json:"implementations"`
}

type coverageGap struct {
	Axis   string `json:"axis"`
	Reason string `json:"reason"`
	Count  int    `json:"count"`
}

type implementationReport struct {
	Name        string                          `json:"name"`
	Structure   releaseparser.Counts            `json:"structure"`
	Combined    releaseparser.Counts            `json:"combined"`
	Attributes  map[string]releaseparser.Counts `json:"attributes"`
	ParseErrors int                             `json:"parse_errors"`
	Invalid     int                             `json:"invalid_observations"`
	Unsupported []coverageGap                   `json:"unsupported"`
	P50NS       int64                           `json:"p50_ns"`
	P99NS       int64                           `json:"p99_ns"`
	Findings    []releaseparser.Finding         `json:"findings,omitempty"`
}

// titlesOnly marks path- and folder-entry cases unsupported for a D8
// candidate, which parses release titles only: every axis is omitted, so the
// cases stay in its denominators.
func titlesOnly(parse releaseparser.ParseFunc) releaseparser.ParseFunc {
	return func(title string, hints releaseparser.Hints) (releaseparser.Facts, error) {
		if hints.Entry != "" {
			return releaseparser.Facts{}, nil
		}
		return parse(title, hints)
	}
}

func runFiles(provenancePath string, paths []string, details bool, output io.Writer) error {
	if len(paths) == 0 {
		return fmt.Errorf("at least one corpus path is required")
	}
	provenance, provenanceHash, err := load(provenancePath, releaseparser.LoadProvenance)
	if err != nil {
		return err
	}
	cascade, err := newCascade()
	if err != nil {
		return err
	}
	candidates := []candidate{
		{name: "stock-rls", engine: "Go regexp (rls)", kind: "tv", parse: titlesOnly(stockRLS)},
		{name: "arr-cascade", engine: "regexp2", kind: "tv", parse: titlesOnly(cascade.parse), patterns: cascade.coverage},
		{name: "rls-hybrid", engine: "Go regexp (rls) + regexp2", kind: "tv", parse: titlesOnly(cascade.parseHybrid), patterns: cascade.hybrid},
		{name: "runtime-movie", engine: "regexp2", kind: "movie", parse: runtimeProjection.MovieFacts},
	}
	result := evaluation{
		GoVersion: runtime.Version(), Platform: runtime.GOOS + "/" + runtime.GOARCH,
		GOMAXPROCS: runtime.GOMAXPROCS(0), WarmupPasses: 1, TimedPasses: 1,
		ProvenanceSHA256: provenanceHash,
	}
	for _, candidate := range candidates {
		engine := engineReport{Implementation: candidate.name, Engine: candidate.engine, Patterns: candidate.patterns}
		if candidate.name != "runtime-movie" {
			cascadeRules, unchanged := len(candidate.patterns), 0
			for _, pattern := range candidate.patterns {
				if pattern.RE2Compiles {
					unchanged++
				}
			}
			needsRegexp2 := cascadeRules - unchanged
			engine.CascadeRules, engine.RE2CompilesUnchanged, engine.NeedsRegexp2 = &cascadeRules, &unchanged, &needsRegexp2
		}
		result.Engines = append(result.Engines, engine)
	}
	for _, path := range paths {
		corpus, hash, err := load(path, func(reader io.Reader) (releaseparser.Corpus, error) {
			return releaseparser.LoadCorpus(reader, provenance)
		})
		if err != nil {
			return err
		}
		report := corpusReport{ID: corpus.ID, Kind: corpus.Kind, Cases: len(corpus.Cases), SHA256: hash}
		for _, candidate := range candidates {
			if candidate.kind != corpus.Kind {
				continue
			}
			for _, fixture := range corpus.Cases {
				candidate.parse(fixture.Title, fixture.Hints)
			}
			report.Implementations = append(report.Implementations,
				summarize(candidate.name, releaseparser.Evaluate(corpus, candidate.parse), details))
		}
		result.Corpora = append(result.Corpora, report)
	}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	return encoder.Encode(result)
}

func summarize(name string, report releaseparser.Report, details bool) implementationReport {
	result := implementationReport{
		Name: name, Structure: report.Structure, Combined: report.Combined,
		Attributes: report.Attributes, ParseErrors: report.ParseErrors,
		P50NS: report.P50.Nanoseconds(), P99NS: report.P99.Nanoseconds(),
		Unsupported: []coverageGap{},
	}
	byAxis := make(map[string]int)
	for _, finding := range report.Findings {
		switch finding.Result {
		case releaseparser.Unsupported:
			byAxis[finding.Axis]++
		case releaseparser.InvalidObservation:
			result.Invalid++
		}
	}
	for _, axis := range slices.Sorted(maps.Keys(byAxis)) {
		result.Unsupported = append(result.Unsupported, coverageGap{axis, gapReason(name, axis), byAxis[axis]})
	}
	if details {
		result.Findings = report.Findings
	}
	return result
}

func gapReason(name, axis string) string {
	if name == "runtime-movie" {
		return "no_projectable_observation"
	}
	switch axis {
	case "attributes.hardcoded_subs", "attributes.obfuscated", "structure.alternate_titles",
		"structure.secondary_year", "structure.air_date_part", "structure.partial_season",
		"structure.possible_special", "structure.special":
		return "axis_not_implemented"
	}
	if name == "stock-rls" {
		switch axis {
		case "structure.absolute_numbers", "structure.full_season", "structure.multi_season",
			"structure.tmdb_id", "structure.imdb_id", "structure.editions":
			return "axis_not_implemented"
		}
	}
	return "no_projectable_observation"
}

func load[T any](path string, decode func(io.Reader) (T, error)) (T, string, error) {
	var zero T
	raw, err := os.ReadFile(path)
	if err != nil {
		return zero, "", err
	}
	value, err := decode(bytes.NewReader(raw))
	if err != nil {
		return zero, "", fmt.Errorf("%s: %w", path, err)
	}
	return value, digest(raw), nil
}

func digest(raw []byte) string {
	return fmt.Sprintf("%x", sha256.Sum256(raw))
}

func stockRLS(title string, _ releaseparser.Hints) (releaseparser.Facts, error) {
	return projectRLS(rls.ParseString(title)), nil
}

func projectRLS(parsed rls.Release) releaseparser.Facts {
	structure := releaseparser.Axes{
		"title": observation(textOrNil(parsed.Title)),
	}
	if parsed.Year != 0 {
		structure["year"] = observation(parsed.Year)
	}
	if parsed.Series > 0 {
		structure["seasons"] = observation([]int{parsed.Series})
	}
	if parsed.Episode > 0 {
		structure["episodes"] = observation([]int{parsed.Episode})
	}
	if parsed.Year != 0 && parsed.Month != 0 && parsed.Day != 0 {
		structure["air_date"] = observation(fmt.Sprintf("%04d-%02d-%02d", parsed.Year, parsed.Month, parsed.Day))
	}

	source, modifier := sourceAndModifier(parsed.Source, parsed.Other)
	attributes := releaseparser.Axes{
		"source":   observation(textOrNil(source)),
		"modifier": observation(modifier),
		"group":    observation(textOrNil(parsed.Group)),
		"hash":     observation(textOrNil(parsed.Sum)),
		"language": observation(languageCodes(parsed.Language)),
	}
	if revision, ok := projectedRevision(parsed.Version, parsed.Other); ok {
		attributes["revision"] = observation(revision)
	}
	if pixels, err := strconv.Atoi(strings.TrimSuffix(parsed.Resolution, "p")); err == nil {
		attributes["resolution"] = observation(pixels)
	}
	if len(parsed.Codec) == 1 {
		codec := token(parsed.Codec[0])
		switch codec {
		case "avc", "x264":
			codec = "h264"
		case "hevc", "x265":
			codec = "h265"
		}
		attributes["codec"] = observation(codec)
	}
	var hdr []string
	for _, name := range parsed.HDR {
		normalized := token(name)
		if normalized == "dv" || normalized == "dolbyvision" {
			normalized = "dolby_vision"
		}
		hdr = append(hdr, normalized)
	}
	attributes["hdr"] = observation(hdr)

	// Stock rls exposes one season and one episode. Leave the axes that
	// require additional grammar or semantic inference out of this baseline.
	return releaseparser.Facts{Structure: structure, Attributes: attributes}
}

func sourceAndModifier(raw string, other []string) (string, string) {
	source, modifier := token(raw), "none"
	switch source {
	case "uhdbluray":
		source = "bluray"
	case "dvdrip":
		source = "dvd"
	case "ts":
		source = "telesync"
	case "dvdscr":
		source, modifier = "dvd", "screener"
	}
	for _, tag := range other {
		if strings.EqualFold(tag, "REMUX") {
			modifier = "remux"
		}
	}
	return source, modifier
}

var isoCodes = map[string]string{
	"arabic": "ar", "bulgarian": "bg", "catalan": "ca", "chinese": "zh",
	"croatian": "hr", "czech": "cs", "danish": "da", "dutch": "nl",
	"english": "en", "estonian": "et", "finnish": "fi", "french": "fr",
	"german": "de", "greek": "el", "hebrew": "he", "hindi": "hi",
	"hungarian": "hu", "icelandic": "is", "indonesian": "id", "italian": "it",
	"japanese": "ja", "korean": "ko", "latvian": "lv", "lithuanian": "lt",
	"norwegian": "no", "persian": "fa", "polish": "pl", "portuguese": "pt",
	"romanian": "ro", "russian": "ru", "serbian": "sr", "slovak": "sk",
	"slovenian": "sl", "spanish": "es", "swedish": "sv", "tamil": "ta",
	"telugu": "te", "thai": "th", "turkish": "tr", "ukrainian": "uk",
	"vietnamese": "vi", "unknown": "Unknown",
}

func languageCodes(names []string) []string {
	var languages []string
	for _, name := range names {
		key := strings.ToLower(name)
		if code, ok := isoCodes[key]; ok {
			key = code
		}
		languages = append(languages, key)
	}
	return languages
}

type releaseRevision struct {
	Real     int  `json:"real"`
	Version  int  `json:"version"`
	IsRepack bool `json:"is_repack"`
}

func projectedRevision(version string, other []string) (releaseRevision, bool) {
	revision := releaseRevision{Version: 1}
	if version != "" {
		number, err := strconv.Atoi(strings.TrimPrefix(strings.ToLower(version), "v"))
		if err != nil || number < 1 {
			return releaseRevision{}, false
		}
		revision.Version = number
	}
	for _, tag := range other {
		switch token(tag) {
		case "proper":
			revision.Version = max(2, revision.Version)
		case "repack":
			revision.Version = max(2, revision.Version)
			revision.IsRepack = true
		case "realproper":
			revision.Version = max(2, revision.Version)
			revision.Real = 1
		}
	}
	return revision, true
}

func observation(value any) json.RawMessage {
	raw, err := json.Marshal(value)
	if err != nil {
		panic(err) // All projections above use JSON-encodable types.
	}
	return raw
}

func textOrNil(value string) *string {
	if value == "" {
		return nil
	}
	return &value
}

func token(value string) string {
	value = strings.ReplaceAll(value, "-", "")
	value = strings.ReplaceAll(value, ".", "")
	return strings.ToLower(strings.ReplaceAll(value, " ", ""))
}
