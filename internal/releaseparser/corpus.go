// Package releaseparser defines the versioned fixture format and an offline
// conformance runner for release parser candidates.
package releaseparser

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const schemaVersion = 1

type Corpus struct {
	SchemaVersion int    `json:"schema_version"`
	ID            string `json:"id"`
	Kind          string `json:"kind"`
	Cases         []Case `json:"cases"`
}

type Case struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Source    string `json:"source"`
	SourceRef string `json:"source_ref,omitempty"`
	Hints     Hints  `json:"hints"`
	Facts
	ExpectedDifferences map[string]ExpectedDifference `json:"expected_differences,omitempty"`
}

type Hints struct {
	SearchKind string   `json:"search_kind,omitempty"`
	KindHints  []string `json:"kind_hints,omitempty"`
	Adult      bool     `json:"adult,omitempty"`
	// Entry selects the parser entry point. Empty parses a release title;
	// EntryPath parses the title as a file path with folder fallbacks
	// (Sonarr ParsePath, Radarr ParseMoviePath); EntryFolder parses a movie
	// title in folder mode (Radarr ParseMovieTitle with isDir set).
	Entry string `json:"entry,omitempty"`
}

// EntryPath marks a case whose title is a file path. Both '/' and '\'
// separate its components.
const EntryPath = "path"

// EntryFolder marks a movie case whose title is a folder name, where a
// year-first name (2018 Movie Title) is a match.
const EntryFolder = "folder"

// An omitted axis is unasserted in a fixture and unsupported in a candidate
// result. A JSON null is an explicit assertion or observation of absence.
type Facts struct {
	Structure  Axes `json:"structure,omitempty"`
	Attributes Axes `json:"attributes,omitempty"`
}

type Axes map[string]json.RawMessage

type ExpectedDifference struct {
	Actual json.RawMessage `json:"actual"`
	Reason string          `json:"reason"`
	Issue  string          `json:"upstream_issue"`
}

type Provenance struct {
	SchemaVersion int      `json:"schema_version"`
	Sources       []Source `json:"sources"`
}

type Source struct {
	ID          string `json:"id"`
	Origin      string `json:"origin"`
	License     string `json:"license"`
	Description string `json:"description"`
	Repository  string `json:"repository,omitempty"`
	Revision    string `json:"revision,omitempty"`
	Path        string `json:"path,omitempty"`
	LicenseURL  string `json:"license_url,omitempty"`
}

// revision asserts any non-empty subset of its fields. An omitted field makes
// no assertion, so an upstream test that checks only the version stays exact.
type revision struct {
	Real     *int  `json:"real,omitempty"`
	Version  *int  `json:"version,omitempty"`
	IsRepack *bool `json:"is_repack,omitempty"`
}

var slug = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
var attributeToken = regexp.MustCompile(`^[a-z0-9]+(_[a-z0-9]+)*$`)
var imdbID = regexp.MustCompile(`^tt[0-9]+$`)
var commitHash = regexp.MustCompile(`^[0-9a-f]{40}$`)
var githubIssuePath = regexp.MustCompile(`^/[^/]+/[^/]+/issues/[1-9][0-9]*$`)

// ISO 639-1 identifiers plus the explicit unknown sentinel. Original/Any are
// profile policy values, not observations of release-name language.
const languageCodes = " aa ab ae af ak am an ar as av ay az ba be bg bh bi bm bn bo br bs ca ce ch co cr cs cu cv cy da de dv dz ee el en eo es et eu fa ff fi fj fo fr fy ga gd gl gn gu gv ha he hi ho hr ht hu hy hz ia id ie ig ii ik io is it iu ja jv ka kg ki kj kk kl km kn ko kr ks ku kv kw ky la lb lg li ln lo lt lu lv mg mh mi mk ml mn mr ms mt my na nb nd ne ng nl nn no nr nv ny oc oj om or os pa pi pl ps pt qu rm rn ro ru rw sa sc sd se sg si sk sl sm sn so sq sr ss st su sv sw ta te tg th ti tk tl tn to tr ts tt tw ty ug uk ur uz ve vi vo wa wo xh yi yo za zh zu "

// rejected asserts whether the parser returns no result for the title at all,
// as Arr's ParseTitle and ParseMovieTitle return null. It is a structure axis
// of both kinds; false asserts only that some result is returned.
var sharedStructure = map[string]any{
	"title": "", "year": 0, "alternate_titles": []string{}, "rejected": false,
}

var movieStructure = map[string]any{
	"secondary_year": 0, "editions": []string{}, "imdb_id": "", "tmdb_id": 0,
}

var tvStructure = map[string]any{
	"seasons": []int{}, "episodes": []int{}, "absolute_numbers": []int{}, "air_date": "",
	"air_date_part": 0, "full_season": false, "multi_season": false, "partial_season": false,
	"possible_special": false, "special": false,
}

var attributes = map[string]any{
	"source": "", "resolution": 0, "modifier": "", "codec": "", "hdr": []string{},
	"language": []string{}, "group": "", "revision": revision{}, "hash": "",
	"hardcoded_subs": []string{}, "obfuscated": false, containsAxis: []string{},
}

// containsAxis asserts that each listed language is among the parsed
// languages; other parsed languages are allowed. It is scored against the
// observed language axis (observedAxis), never observed directly.
const containsAxis = "language_contains"

// observedAxis names the parser observation an asserted axis is scored against.
func observedAxis(axis string) string {
	if axis == containsAxis {
		return "language"
	}
	return axis
}

func LoadProvenance(reader io.Reader) (Provenance, error) {
	var provenance Provenance
	if err := decode(reader, &provenance); err != nil {
		return Provenance{}, fmt.Errorf("read provenance: %w", err)
	}
	if _, err := provenance.index(); err != nil {
		return Provenance{}, err
	}
	return provenance, nil
}

func (provenance Provenance) index() (map[string]Source, error) {
	if provenance.SchemaVersion != schemaVersion || len(provenance.Sources) == 0 {
		return nil, fmt.Errorf("provenance requires schema_version %d and at least one source", schemaVersion)
	}
	sources := make(map[string]Source)
	for _, source := range provenance.Sources {
		if !slug.MatchString(source.ID) || sources[source.ID].ID != "" ||
			strings.TrimSpace(source.License) == "" || strings.TrimSpace(source.Description) == "" {
			return nil, fmt.Errorf("invalid or duplicate provenance source %q", source.ID)
		}
		switch source.Origin {
		case "synthetic":
			if source.Repository != "" || source.Revision != "" || source.Path != "" || source.LicenseURL != "" {
				return nil, fmt.Errorf("synthetic source %q has upstream attribution fields", source.ID)
			}
		case "upstream":
			if !httpsURL(source.Repository) || !commitHash.MatchString(source.Revision) ||
				strings.TrimSpace(source.Path) == "" || !httpsURL(source.LicenseURL) {
				return nil, fmt.Errorf("upstream source %q requires repository, full commit, path and license URL", source.ID)
			}
		default:
			return nil, fmt.Errorf("source %q has unknown origin %q", source.ID, source.Origin)
		}
		sources[source.ID] = source
	}
	return sources, nil
}

func LoadCorpus(reader io.Reader, provenance Provenance) (Corpus, error) {
	var corpus Corpus
	if err := decode(reader, &corpus); err != nil {
		return Corpus{}, fmt.Errorf("read corpus: %w", err)
	}
	if corpus.SchemaVersion != schemaVersion || !slug.MatchString(corpus.ID) || !validKind(corpus.Kind) || len(corpus.Cases) == 0 {
		return Corpus{}, fmt.Errorf("corpus requires schema_version %d, a valid id and kind, and at least one case", schemaVersion)
	}
	sources, err := provenance.index()
	if err != nil {
		return Corpus{}, err
	}
	seen := make(map[string]bool)
	for _, fixture := range corpus.Cases {
		if !slug.MatchString(fixture.ID) || seen[fixture.ID] {
			return Corpus{}, fmt.Errorf("invalid or duplicate case id %q", fixture.ID)
		}
		if err := validateCase(corpus.Kind, fixture, sources); err != nil {
			return Corpus{}, fmt.Errorf("case %q: %w", fixture.ID, err)
		}
		seen[fixture.ID] = true
	}
	return corpus, nil
}

func validateCase(kind string, fixture Case, sources map[string]Source) error {
	source, exists := sources[fixture.Source]
	if !exists {
		return fmt.Errorf("unknown provenance source %q", fixture.Source)
	}
	if source.Origin == "upstream" && strings.TrimSpace(fixture.SourceRef) == "" {
		return fmt.Errorf("upstream case requires a source_ref")
	}
	if source.Origin == "synthetic" && fixture.SourceRef != "" {
		return fmt.Errorf("synthetic case cannot have a source_ref")
	}
	if fixture.Title == "" {
		return fmt.Errorf("title is required")
	}
	if fixture.Hints.SearchKind != "" && fixture.Hints.SearchKind != kind {
		return fmt.Errorf("search kind must match corpus kind")
	}
	switch fixture.Hints.Entry {
	case "", EntryPath:
	case EntryFolder:
		if kind != "movie" {
			return fmt.Errorf("folder entry requires a movie corpus")
		}
	default:
		return fmt.Errorf("unknown entry %q", fixture.Hints.Entry)
	}
	for _, hint := range fixture.Hints.KindHints {
		if !validKind(hint) {
			return fmt.Errorf("invalid kind hint %q", hint)
		}
	}
	if len(fixture.Structure)+len(fixture.Attributes) == 0 {
		return fmt.Errorf("at least one assertion is required")
	}
	for section, axes := range map[string]Axes{"structure": fixture.Structure, "attributes": fixture.Attributes} {
		for axis, value := range axes {
			key := section + "." + axis
			if _, err := axisValue(kind, section, axis, value); err != nil {
				return fmt.Errorf("%s: %w", key, err)
			}
		}
	}
	for key, difference := range fixture.ExpectedDifferences {
		section, axis, _ := strings.Cut(key, ".")
		var expected json.RawMessage
		switch section {
		case "structure":
			expected = fixture.Structure[axis]
		case "attributes":
			expected = fixture.Attributes[axis]
		}
		if expected == nil || strings.TrimSpace(difference.Reason) == "" || !upstreamIssue(difference.Issue, sources[fixture.Source]) {
			return fmt.Errorf("expected difference %q requires an asserted axis, reason and upstream issue URL", key)
		}
		canonical, _ := axisValue(kind, section, axis, expected)
		actual, err := axisValue(kind, section, observedAxis(axis), difference.Actual)
		if err != nil || agrees(axis, canonical, actual) {
			return fmt.Errorf("expected difference %q requires a distinct valid actual value", key)
		}
	}
	return nil
}

func axisValue(kind, section, axis string, raw json.RawMessage) ([]byte, error) {
	sample := sharedStructure[axis]
	switch {
	case section == "attributes":
		sample = attributes[axis]
	case sample == nil && kind == "movie":
		sample = movieStructure[axis]
	case sample == nil && kind == "tv":
		sample = tvStructure[axis]
	}
	if sample == nil {
		return nil, fmt.Errorf("unknown axis")
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		if axis == containsAxis {
			return nil, fmt.Errorf("%s requires at least one language: use language to assert absence", axis)
		}
		return []byte("null"), nil
	}
	switch sample.(type) {
	case string:
		var value string
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, err
		}
		if err := validateString(axis, value); err != nil {
			return nil, err
		}
		return json.Marshal(value)
	case int:
		var value int
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, err
		}
		if value < 1 || (kind == "movie" && (axis == "year" || axis == "secondary_year") && (value < 1800 || value > 2099)) {
			return nil, fmt.Errorf("out-of-range integer %d", value)
		}
		return json.Marshal(value)
	case bool:
		var value bool
		if err := json.Unmarshal(raw, &value); err != nil {
			return nil, err
		}
		return json.Marshal(value)
	case []string:
		values, err := array[string](raw)
		if err != nil {
			return nil, err
		}
		for _, value := range values {
			if strings.TrimSpace(value) == "" {
				return nil, fmt.Errorf("empty array value")
			}
			switch axis {
			case "hdr":
				if !slices.Contains([]string{"hdr10", "hdr10plus", "dolby_vision", "hlg"}, value) {
					return nil, fmt.Errorf("invalid HDR token %q", value)
				}
			case "language", "hardcoded_subs", containsAxis:
				if value != "Unknown" && (len(value) != 2 || !strings.Contains(languageCodes, " "+value+" ")) {
					return nil, fmt.Errorf("invalid language code %q", value)
				}
			}
		}
		if axis == containsAxis && len(values) == 0 {
			return nil, fmt.Errorf("%s requires at least one language", axis)
		}
		if axis == "hdr" || axis == "language" || axis == "hardcoded_subs" || axis == containsAxis {
			return set(values)
		}
		return json.Marshal(values)
	case []int:
		values, err := array[int](raw)
		if err != nil {
			return nil, err
		}
		for _, value := range values {
			if value < 0 {
				return nil, fmt.Errorf("negative numbering value %d", value)
			}
		}
		return set(values)
	case revision:
		var value revision
		if err := decode(bytes.NewReader(raw), &value); err != nil {
			return nil, err
		}
		if value.Real == nil && value.Version == nil && value.IsRepack == nil {
			return nil, fmt.Errorf("revision requires at least one of real, version and is_repack")
		}
		if (value.Real != nil && *value.Real < 0) || (value.Version != nil && *value.Version < 1) {
			return nil, fmt.Errorf("revision requires real >= 0 and version >= 1")
		}
		if value.IsRepack != nil && *value.IsRepack && value.Version != nil && *value.Version < 2 {
			return nil, fmt.Errorf("repack revision requires version >= 2")
		}
		return json.Marshal(value)
	default:
		panic("unsupported axis schema type")
	}
}

func validateString(axis, value string) error {
	if strings.TrimSpace(value) == "" {
		return fmt.Errorf("empty string: use null to assert absence")
	}
	switch axis {
	case "air_date":
		if _, err := time.Parse(time.DateOnly, value); err != nil {
			return fmt.Errorf("invalid air date: %w", err)
		}
	case "imdb_id":
		if !imdbID.MatchString(value) {
			return fmt.Errorf("invalid IMDb id %q", value)
		}
	case "modifier":
		switch value {
		case "none", "regional", "screener", "rawhd", "brdisk", "remux":
		default:
			return fmt.Errorf("invalid modifier %q", value)
		}
	case "source", "codec":
		if !attributeToken.MatchString(value) {
			return fmt.Errorf("invalid token %q", value)
		}
	}
	return nil
}

func array[T int | string](raw json.RawMessage) ([]T, error) {
	var elements []*T
	if err := json.Unmarshal(raw, &elements); err != nil {
		return nil, err
	}
	values := make([]T, 0, len(elements))
	for _, element := range elements {
		if element == nil {
			return nil, fmt.Errorf("array element cannot be null")
		}
		values = append(values, *element)
	}
	return values, nil
}

func set[T int | string](values []T) ([]byte, error) {
	slices.Sort(values)
	for i := 1; i < len(values); i++ {
		if values[i-1] == values[i] {
			return nil, fmt.Errorf("duplicate set member %v", values[i])
		}
	}
	return json.Marshal(values)
}

func validKind(kind string) bool {
	return kind == "movie" || kind == "tv"
}

func httpsURL(text string) bool {
	value, err := url.Parse(text)
	return err == nil && value.Scheme == "https" && value.Hostname() != "" && value.User == nil
}

// V1 supports GitHub issue references, the tracker used by the pinned parser
// authorities. Existence, relevance and review remain a human import gate.
func upstreamIssue(text string, source Source) bool {
	if !httpsURL(text) {
		return false
	}
	value, _ := url.Parse(text)
	if value.Host != "github.com" || value.RawQuery != "" || !githubIssuePath.MatchString(value.Path) {
		return false
	}
	if source.Origin == "upstream" {
		repository, err := url.Parse(source.Repository)
		if err != nil || repository.Host != value.Host || !strings.HasPrefix(value.Path, strings.TrimSuffix(repository.Path, "/")+"/issues/") {
			return false
		}
	}
	return true
}

func decode(reader io.Reader, value any) error {
	data, err := io.ReadAll(reader)
	if err != nil {
		return err
	}
	if !utf8.Valid(data) {
		return fmt.Errorf("document is not UTF-8")
	}
	tokens := json.NewDecoder(bytes.NewReader(data))
	if err := uniqueJSONKeys(tokens); err != nil {
		return err
	}
	if _, err := tokens.Token(); err != io.EOF {
		return fmt.Errorf("unexpected data after JSON document")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	return decoder.Decode(value)
}

func uniqueJSONKeys(decoder *json.Decoder) error {
	token, err := decoder.Token()
	if err != nil {
		return err
	}
	if token != json.Delim('{') && token != json.Delim('[') {
		return nil
	}
	keys := make(map[string]bool)
	for decoder.More() {
		if token == json.Delim('{') {
			keyToken, err := decoder.Token()
			if err != nil {
				return err
			}
			key := strings.ToLower(keyToken.(string))
			if keys[key] {
				return fmt.Errorf("duplicate JSON key %q", key)
			}
			keys[key] = true
		}
		if err := uniqueJSONKeys(decoder); err != nil {
			return err
		}
	}
	_, err = decoder.Token()
	return err
}
