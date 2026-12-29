package releaseparser

import (
	"strings"
	"testing"
)

func TestLoadCorpusRejectsMalformedFixtures(t *testing.T) {
	const valid = `{"schema_version":1,"id":"synthetic-movie","kind":"movie","cases":[
	{"id":"sample","title":"Synthetic.2000","source":"synthetic","structure":{"year":2000},
	"attributes":{"group":null,"revision":{"real":0,"version":1,"is_repack":false},"language_contains":["fr"]}}]}`
	provenance := Provenance{SchemaVersion: 1, Sources: []Source{{ID: "synthetic", Origin: "synthetic", License: "AGPL-3.0-only", Description: "Example"}}}
	if _, err := LoadCorpus(strings.NewReader(valid), provenance); err != nil {
		t.Fatal(err)
	}
	// A language_contains expected difference names an observed language set
	// that lacks a listed language, so an empty observation is valid.
	pathEntry := strings.Replace(valid, `"structure":`, `"hints":{"search_kind":"movie","entry":"path"},"structure":`, 1)
	if _, err := LoadCorpus(strings.NewReader(pathEntry), provenance); err != nil {
		t.Fatalf("path entry: %v", err)
	}
	folderEntry := strings.Replace(valid, `"structure":`, `"hints":{"search_kind":"movie","entry":"folder"},"structure":`, 1)
	if _, err := LoadCorpus(strings.NewReader(folderEntry), provenance); err != nil {
		t.Fatalf("folder entry: %v", err)
	}
	tvFolder := `{"schema_version":1,"id":"synthetic-tv","kind":"tv","cases":[
	{"id":"sample","title":"Synthetic.S01E01","source":"synthetic","hints":{"entry":"folder"},"structure":{"seasons":[1]}}]}`
	if _, err := LoadCorpus(strings.NewReader(tvFolder), provenance); err == nil {
		t.Fatal("accepted a folder entry in a TV corpus")
	}
	withDifference := strings.Replace(valid, `"structure":`, `"source":"upstream-example","source_ref":"Example.cs:1","expected_differences":{"attributes.language_contains":{"actual":[],"reason":"pending","upstream_issue":"https://github.com/Radarr/Radarr/issues/1"}},"structure":`, 1)
	upstream := Provenance{SchemaVersion: 1, Sources: []Source{{
		ID: "upstream-example", Origin: "upstream", License: "GPL-3.0-only", Description: "Example",
		Repository: "https://github.com/Radarr/Radarr", Revision: strings.Repeat("0", 40), Path: "Example.cs",
		LicenseURL: "https://github.com/Radarr/Radarr/blob/main/LICENSE",
	}}}
	withDifference = strings.Replace(withDifference, `"source":"synthetic",`, ``, 1)
	if _, err := LoadCorpus(strings.NewReader(withDifference), upstream); err != nil {
		t.Fatalf("language_contains expected difference: %v", err)
	}

	for _, tc := range []struct {
		name string
		old  string
		new  string
	}{
		{"wrong schema version", `"schema_version":1`, `"schema_version":2`},
		{"unknown record field", `"id":"sample"`, `"case_id":"sample"`},
		{"unknown source", `"source":"synthetic"`, `"source":"unknown"`},
		{"wrong kind in hint", `"structure":`, `"hints":{"search_kind":"tv"},"structure":`},
		{"no assertions", `"structure":{"year":2000},
	"attributes":{"group":null,"revision":{"real":0,"version":1,"is_repack":false},"language_contains":["fr"]}`, `"structure":{}`},
		{"unsupported kind-specific field", `"year":2000`, `"seasons":[1]`},
		{"out of range movie year", `"year":2000`, `"year":1799`},
		{"negative resolution", `"group":null`, `"resolution":-1`},
		{"misspelled modifier", `"group":null`, `"modifier":"reumx"`},
		{"invalid HDR", `"group":null`, `"hdr":["not valid!"]`},
		{"unnormalized language", `"group":null`, `"language":["English"]`},
		{"invalid subtitle language", `"group":null`, `"hardcoded_subs":["???"]`},
		{"null language_contains", `"group":null`, `"language_contains":null`},
		{"empty language_contains", `"group":null`, `"language_contains":[]`},
		{"unnormalized language_contains", `"group":null`, `"language_contains":["French"]`},
		{"duplicate language_contains", `"group":null`, `"language_contains":["fr","fr"]`},
		{"language_contains difference that satisfies it", `"structure":`, `"expected_differences":{"attributes.language_contains":{"actual":["en","fr"],"reason":"pending","upstream_issue":"https://github.com/example/example/issues/1"}},"structure":`},
		{"negative ID", `"year":2000`, `"tmdb_id":-1`},
		{"repack needs later version", `"is_repack":false`, `"is_repack":true`},
		{"wrong type", `"year":2000`, `"year":"2000"`},
		{"unknown entry", `"structure":`, `"hints":{"entry":"directory"},"structure":`},
		{"non-string entry", `"structure":`, `"hints":{"entry":true},"structure":`},
		{"non-boolean rejected", `"year":2000`, `"rejected":"yes"`},
		{"numeric rejected", `"year":2000`, `"rejected":1`},
		{"rejected as attribute", `"group":null`, `"rejected":true`},
		{"null array member", `"year":2000`, `"alternate_titles":[null]`},
		{"empty revision", `{"real":0,"version":1,"is_repack":false}`, `{}`},
		{"partial repack needs later version", `"real":0,"version":1,"is_repack":false`, `"version":1,"is_repack":true`},
		{"partial revision negative real", `"real":0,"version":1,"is_repack":false`, `"real":-1`},
		{"partial revision zero version", `"real":0,"version":1,"is_repack":false`, `"version":0`},
		{"unknown revision field", `"is_repack":false`, `"is_repack":false,"proper":true`},
		{"expected difference unlinked", `"structure":`, `"expected_differences":{"structure.year":{"actual":2001,"reason":"pending"}},"structure":`},
		{"expected difference arbitrary page", `"structure":`, `"expected_differences":{"structure.year":{"actual":2001,"reason":"pending","upstream_issue":"https://example.invalid/"}},"structure":`},
		{"expected difference repository page", `"structure":`, `"expected_differences":{"structure.year":{"actual":2001,"reason":"pending","upstream_issue":"https://github.com/Sonarr/Sonarr"}},"structure":`},
		{"expected difference masks an unasserted field", `"structure":`, `"expected_differences":{"structure.title":{"actual":"Other","reason":"pending","upstream_issue":"https://example.invalid/issues/1"}},"structure":`},
		{"duplicate case id", `}]}`, `},{"id":"sample","title":"Another.2001","source":"synthetic","structure":{"year":2001}}]}`},
		{"duplicate assertion key", `"year":2000`, `"year":1900,"year":2000`},
		{"invalid UTF-8", "Synthetic.2000", "\xff"},
		{"trailing JSON", `}]}`, `}]}{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			invalid := strings.Replace(valid, tc.old, tc.new, 1)
			if invalid == valid {
				t.Fatal("test did not produce a mutation")
			}
			if _, err := LoadCorpus(strings.NewReader(invalid), provenance); err == nil {
				t.Fatal("accepted an invalid corpus")
			}
		})
	}
}

func TestUpstreamProvenanceRequiresPinnedAttribution(t *testing.T) {
	const valid = `{"schema_version":1,"sources":[{
	"id":"test-upstream","origin":"upstream","license":"GPL-3.0-only","description":"Example fixture",
	"repository":"https://example.invalid/repo","revision":"0123456789012345678901234567890123456789",
	"path":"tests/Fixture.cs","license_url":"https://example.invalid/repo/license"}]}`
	if _, err := LoadProvenance(strings.NewReader(valid)); err != nil {
		t.Fatal(err)
	}
	invalid := strings.Replace(valid, "0123456789012345678901234567890123456789", "main", 1)
	if _, err := LoadProvenance(strings.NewReader(invalid)); err == nil {
		t.Fatal("accepted mutable upstream provenance")
	}
}

func TestLoadCorpusValidatesProvenance(t *testing.T) {
	const corpus = `{"schema_version":1,"id":"synthetic-tv","kind":"tv","cases":[
	{"id":"sample","title":"Synthetic.S01E01","source":"synthetic","structure":{"episodes":[1]}}]}`
	provenance := Provenance{SchemaVersion: 1, Sources: []Source{{ID: "synthetic", Origin: "unknown"}}}
	if _, err := LoadCorpus(strings.NewReader(corpus), provenance); err == nil {
		t.Fatal("accepted unvalidated provenance")
	}
}

func TestFixtureCollections(t *testing.T) {
	for _, tc := range []struct {
		section string
		axis    string
		value   string
	}{
		{"structure", "seasons", `[-1]`},
		{"structure", "episodes", `[2,1,2]`},
		{"attributes", "hdr", `["hdr10","hdr10"]`},
	} {
		if _, err := axisValue("tv", tc.section, tc.axis, []byte(tc.value)); err == nil {
			t.Errorf("accepted %s.%s = %s", tc.section, tc.axis, tc.value)
		}
	}
	fixture := Case{
		Title:  "Synthetic.S01E01",
		Source: "synthetic",
		Facts:  Facts{Attributes: Axes{"language": []byte(`["en","fr"]`)}},
		ExpectedDifferences: map[string]ExpectedDifference{
			"attributes.language": {Actual: []byte(`["fr","en"]`), Reason: "example", Issue: "https://github.com/Sonarr/Sonarr/issues/1"},
		},
	}
	if err := validateCase("tv", fixture, map[string]Source{"synthetic": {Origin: "synthetic"}}); err == nil || !strings.Contains(err.Error(), "distinct valid actual") {
		t.Fatalf("expected reordered-set rejection, got %v", err)
	}
}

func TestUpstreamIssueReferences(t *testing.T) {
	source := Source{Origin: "upstream", Repository: "https://github.com/Sonarr/Sonarr"}
	for _, tc := range []struct {
		url  string
		want bool
	}{
		{"https://github.com/Sonarr/Sonarr/issues/123#issuecomment-456", true},
		{"https://github.com/Radarr/Radarr/issues/123", false},
		{"https://github.com/Sonarr/Sonarr/issues/0", false},
		{"https://github.com/Sonarr/Sonarr/issues/new", false},
		{"https://github.com/Sonarr/Sonarr/pull/123", false},
		{"https://github.com/Sonarr/Sonarr/issues/123?redirect=other", false},
		{"https://example.invalid/", false},
	} {
		if got := upstreamIssue(tc.url, source); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.url, got, tc.want)
		}
	}
	for _, axis := range []string{"language", "hardcoded_subs"} {
		if _, err := axisValue("movie", "attributes", axis, []byte(`["en","Unknown"]`)); err != nil {
			t.Fatalf("valid language vocabulary: %v", err)
		}
	}
}
