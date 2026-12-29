package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/contracttest"
)

// OPN-019 attribute agreement: stock rls and the maintained runtime parser,
// per media kind and per axis, against the same corpus assertions. The
// report carries only aggregate counts, so it can be committed (D24) and
// reproduced byte for byte. It holds no latency, which varies by host.

// rlsModule is the rls fork the eval module pins in go.mod. The agreement test
// checks that go.mod still names it, so the report cannot drift from the pin.
const rlsModule = "github.com/autobrr/rls v0.8.1"

const agreementFormat = "bonnyread-attribute-agreement"

// requiredAxes are the attribute axes OPN-019 and EVL-016 name, in report
// order. Each is always reported, with zero assertions when the corpus has
// none, so a gap stays visible instead of vanishing from the table.
// language_contains is the membership form of the language axis.
var requiredAxes = []struct{ axis, source string }{
	{"source", "OPN-019"},
	{"resolution", "OPN-019"},
	{"modifier", "OPN-019"},
	{"codec", "OPN-019"},
	{"hdr", "OPN-019"},
	{"language", "OPN-019"},
	{"language_contains", "OPN-019"},
	{"group", "EVL-016"},
	{"revision", "EVL-016"},
}

// Axis status values.
const (
	statusMeasured    = "measured"
	statusNoReference = "no_reference_assertions"
)

// Unsupported reasons. entry_not_title marks path and folder cases, which the
// rls adapter does not parse; it receives release titles only.
const (
	reasonEntryNotTitle      = "entry_not_title"
	reasonAxisNotImplemented = "axis_not_implemented"
	reasonNoObservation      = "no_projectable_observation"
)

type agreementReport struct {
	Format     string            `json:"format"`
	RLS        string            `json:"rls"`
	Provenance map[string]string `json:"provenance_sha256"`
	Corpora    []agreementCorpus `json:"corpora"`
}

type agreementCorpus struct {
	ID        string         `json:"id"`
	Kind      string         `json:"kind"`
	Reference string         `json:"reference"`
	SHA256    string         `json:"sha256"`
	Cases     int            `json:"cases"`
	Entries   map[string]int `json:"entries"`
	Overall   []overallScore `json:"overall"`
	Axes      []axisScore    `json:"axes"`
}

type overallScore struct {
	Implementation string `json:"implementation"`
	Structure      score  `json:"structure"`
	Combined       score  `json:"combined"`
	ParseErrors    int    `json:"parse_errors"`
	Invalid        int    `json:"invalid_observations"`
}

type axisScore struct {
	Axis            string        `json:"axis"`
	RequiredBy      string        `json:"required_by,omitempty"`
	Assertions      int           `json:"assertions"`
	Status          string        `json:"status"`
	Implementations []axisOutcome `json:"implementations"`
}

type axisOutcome struct {
	Implementation string        `json:"implementation"`
	Matching       int           `json:"matching"`
	Mismatching    int           `json:"mismatching"`
	Invalid        int           `json:"invalid"`
	Unsupported    []coverageGap `json:"unsupported"`
}

type score struct {
	Matching int `json:"matching"`
	Total    int `json:"total"`
}

// agreementInput is one corpus file with the provenance that validates it.
// wantSHA256, when set, pins the file's digest before it is scored.
type agreementInput struct {
	path, provenance, reference, wantSHA256 string
}

type agreementParser struct {
	name  string
	parse releaseparser.ParseFunc
}

// agreementParsers returns the two implementations OPN-019 compares for a
// kind: stock rls, which parses release titles of either kind, and the
// maintained runtime parser for that kind.
func agreementParsers(projection contracttest.Projection, kind string) []agreementParser {
	runtimeParser := agreementParser{"runtime-movie", projection.MovieFacts}
	if kind == "tv" {
		runtimeParser = agreementParser{"runtime-tv", projection.TVFacts}
	}
	return []agreementParser{{"stock-rls", titlesOnly(stockRLS)}, runtimeParser}
}

// syntheticInputs lists Bonnyread's authored corpora. They are the only
// reference for codec and HDR, which the pinned Arr parsers do not model.
func syntheticInputs(directory string) []agreementInput {
	provenance := filepath.Join(directory, "provenance.json")
	return []agreementInput{
		{path: filepath.Join(directory, "movie.json"), provenance: provenance, reference: "bonnyread-synthetic"},
		{path: filepath.Join(directory, "tv.json"), provenance: provenance, reference: "bonnyread-synthetic"},
	}
}

// arrInputs lists the pinned Arr exports in an export directory, pinned to the
// digests in scripts/parser-corpora-manifest.json.
func arrInputs(directory, export, manifestPath string) ([]agreementInput, error) {
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return nil, err
	}
	var manifest struct {
		CorpusSHA256 map[string]string `json:"corpus_sha256"`
	}
	if err := json.Unmarshal(raw, &manifest); err != nil {
		return nil, fmt.Errorf("%s: %w", manifestPath, err)
	}
	provenance := filepath.Join(directory, "arr-provenance.json")
	var inputs []agreementInput
	for _, name := range []string{"radarr-movie.json", "sonarr-tv.json"} {
		want := manifest.CorpusSHA256[name]
		if len(want) != 64 {
			return nil, fmt.Errorf("%s: no corpus digest for %s", manifestPath, name)
		}
		inputs = append(inputs, agreementInput{
			path: filepath.Join(export, name), provenance: provenance, reference: "arr-pinned", wantSHA256: want,
		})
	}
	return inputs, nil
}

func runAgreement(projection contracttest.Projection, inputs []agreementInput, output io.Writer) error {
	report, err := buildAgreement(projection, inputs)
	if err != nil {
		return err
	}
	encoder := json.NewEncoder(output)
	encoder.SetIndent("", "  ")
	return encoder.Encode(report)
}

func buildAgreement(projection contracttest.Projection, inputs []agreementInput) (agreementReport, error) {
	if len(inputs) == 0 {
		return agreementReport{}, fmt.Errorf("at least one corpus is required")
	}
	report := agreementReport{Format: agreementFormat, RLS: rlsModule, Provenance: map[string]string{}}
	provenances := map[string]releaseparser.Provenance{}
	for _, input := range inputs {
		provenance, ok := provenances[input.provenance]
		if !ok {
			loaded, hash, err := load(input.provenance, releaseparser.LoadProvenance)
			if err != nil {
				return agreementReport{}, err
			}
			provenance = loaded
			provenances[input.provenance] = loaded
			report.Provenance[filepath.Base(input.provenance)] = hash
		}
		// Check the pin before validating, so an unpinned export is never parsed.
		raw, err := os.ReadFile(input.path)
		if err != nil {
			return agreementReport{}, err
		}
		hash := digest(raw)
		if input.wantSHA256 != "" && hash != input.wantSHA256 {
			return agreementReport{}, fmt.Errorf("%s: SHA-256 %s, expected %s", filepath.Base(input.path), hash, input.wantSHA256)
		}
		corpus, err := releaseparser.LoadCorpus(bytes.NewReader(raw), provenance)
		if err != nil {
			return agreementReport{}, fmt.Errorf("%s: %w", input.path, err)
		}
		report.Corpora = append(report.Corpora, scoreAgreement(projection, corpus, hash, input.reference))
	}
	return report, nil
}

func scoreAgreement(projection contracttest.Projection, corpus releaseparser.Corpus, hash, reference string) agreementCorpus {
	result := agreementCorpus{
		ID: corpus.ID, Kind: corpus.Kind, Reference: reference, SHA256: hash,
		Cases: len(corpus.Cases), Entries: map[string]int{},
	}
	entries := make(map[string]string, len(corpus.Cases))
	for _, fixture := range corpus.Cases {
		entry := fixture.Hints.Entry
		if entry == "" {
			entry = "title"
		}
		entries[fixture.ID] = entry
		result.Entries[entry]++
	}

	type tally struct {
		mismatching, invalid int
		unsupported          map[string]int
	}
	parsers := agreementParsers(projection, corpus.Kind)
	reports := make([]releaseparser.Report, len(parsers))
	tallies := make([]map[string]*tally, len(parsers))
	assertions := map[string]int{}
	for index, parser := range parsers {
		reports[index] = releaseparser.Evaluate(corpus, parser.parse)
		invalid := 0
		tallies[index] = map[string]*tally{}
		for _, finding := range reports[index].Findings {
			if finding.Result == releaseparser.InvalidObservation {
				invalid++
			}
			axis, ok := attributeAxis(finding.Axis)
			if !ok {
				continue
			}
			current := tallies[index][axis]
			if current == nil {
				current = &tally{unsupported: map[string]int{}}
				tallies[index][axis] = current
			}
			switch finding.Result {
			case releaseparser.Unsupported:
				current.unsupported[unsupportedReason(parser.name, axis, entries[finding.CaseID])]++
			case releaseparser.InvalidObservation:
				current.invalid++
			default:
				current.mismatching++
			}
		}
		for axis, counts := range reports[index].Attributes {
			assertions[axis] = counts.Total
		}
		result.Overall = append(result.Overall, overallScore{
			Implementation: parser.name,
			Structure:      score{reports[index].Structure.Matching, reports[index].Structure.Total},
			Combined:       score{reports[index].Combined.Matching, reports[index].Combined.Total},
			ParseErrors:    reports[index].ParseErrors,
			Invalid:        invalid,
		})
	}

	axes := make([]string, 0, len(requiredAxes)+len(assertions))
	requiredBy := map[string]string{}
	for _, required := range requiredAxes {
		axes = append(axes, required.axis)
		requiredBy[required.axis] = required.source
	}
	for _, axis := range slices.Sorted(maps.Keys(assertions)) {
		if !slices.Contains(axes, axis) {
			axes = append(axes, axis)
		}
	}
	for _, axis := range axes {
		row := axisScore{Axis: axis, RequiredBy: requiredBy[axis], Assertions: assertions[axis], Status: statusMeasured}
		if row.Assertions == 0 {
			row.Status = statusNoReference
		}
		for index, parser := range parsers {
			outcome := axisOutcome{
				Implementation: parser.name,
				Matching:       reports[index].Attributes[axis].Matching,
				Unsupported:    []coverageGap{},
			}
			if current := tallies[index][axis]; current != nil {
				outcome.Mismatching, outcome.Invalid = current.mismatching, current.invalid
				for _, reason := range slices.Sorted(maps.Keys(current.unsupported)) {
					outcome.Unsupported = append(outcome.Unsupported, coverageGap{axis, reason, current.unsupported[reason]})
				}
			}
			row.Implementations = append(row.Implementations, outcome)
		}
		result.Axes = append(result.Axes, row)
	}
	return result
}

// attributeAxis returns the attribute axis of a finding key such as
// "attributes.source". Structure findings and parse errors have none.
func attributeAxis(key string) (string, bool) {
	const prefix = "attributes."
	if len(key) <= len(prefix) || key[:len(prefix)] != prefix {
		return "", false
	}
	return key[len(prefix):], true
}

func unsupportedReason(implementation, axis, entry string) string {
	if implementation != "stock-rls" {
		return reasonNoObservation
	}
	if entry != "title" {
		return reasonEntryNotTitle
	}
	switch axis {
	case "hardcoded_subs", "obfuscated":
		return reasonAxisNotImplemented
	}
	return reasonNoObservation
}
