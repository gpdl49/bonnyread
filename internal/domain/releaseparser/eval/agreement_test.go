package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
)

const (
	agreementFixtures = "../../../../testdata/release-parser"
	agreementRecord   = agreementFixtures + "/attribute-agreement.json"
	agreementManifest = "../../../../scripts/parser-corpora-manifest.json"
)

func recordedAgreement(t *testing.T) ([]byte, agreementReport) {
	t.Helper()
	raw, err := os.ReadFile(agreementRecord)
	if err != nil {
		t.Fatal(err)
	}
	var report agreementReport
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&report); err != nil {
		t.Fatal(err)
	}
	return raw, report
}

// TestAttributeAgreementRecord checks the committed report's shape and that
// its synthetic rows reproduce on every run. The Arr rows need the private
// export; TestAttributeAgreementArr reproduces them.
func TestAttributeAgreementRecord(t *testing.T) {
	_, recorded := recordedAgreement(t)
	if recorded.Format != agreementFormat || recorded.RLS != rlsModule {
		t.Fatalf("unexpected record header: %q %q", recorded.Format, recorded.RLS)
	}
	gomod, err := os.ReadFile("go.mod")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(gomod), "replace github.com/moistari/rls => "+rlsModule+"\n") {
		t.Fatalf("go.mod no longer pins %s; re-measure and update rlsModule", rlsModule)
	}

	wantKinds := map[string]string{
		"synthetic-movie": "movie", "synthetic-tv": "tv",
		"radarr-parsertests": "movie", "sonarr-parsertests": "tv",
	}
	if len(recorded.Corpora) != len(wantKinds) {
		t.Fatalf("record has %d corpora, want %d", len(recorded.Corpora), len(wantKinds))
	}
	for _, corpus := range recorded.Corpora {
		if wantKinds[corpus.ID] != corpus.Kind {
			t.Fatalf("unexpected corpus %s (%s)", corpus.ID, corpus.Kind)
		}
		checkAgreementInvariants(t, corpus)
	}

	synthetic, err := buildAgreement(runtimeProjection, syntheticInputs(agreementFixtures))
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(synthetic.Corpora, recorded.Corpora[:2]) {
		t.Fatal("synthetic agreement differs from attribute-agreement.json; regenerate it (see attribute-agreement.md)")
	}
	if synthetic.Provenance["provenance.json"] != recorded.Provenance["provenance.json"] {
		t.Fatal("synthetic provenance digest differs from attribute-agreement.json")
	}
}

// TestAttributeAgreementArr reproduces the committed report byte for byte
// from the private pinned export, then logs only aggregate counts (D24).
func TestAttributeAgreementArr(t *testing.T) {
	export := os.Getenv("BONNYREAD_SONARR_EXPORT")
	if export == "" {
		export = os.Getenv("BONNYREAD_RADARR_EXPORT")
	}
	if export == "" {
		t.Skip("set BONNYREAD_SONARR_EXPORT or BONNYREAD_RADARR_EXPORT to a private local Arr export directory")
	}
	// Failures print fixed text only: an error from a private export could
	// quote upstream values, and CI shows these lines (D24).
	arr, err := arrInputs(agreementFixtures, export, agreementManifest)
	if err != nil {
		t.Fatal("pinned Arr export manifest could not be read")
	}
	var output bytes.Buffer
	if err := runAgreement(runtimeProjection, append(syntheticInputs(agreementFixtures), arr...), &output); err != nil {
		t.Fatal("pinned Arr export failed digest or validation checks")
	}
	raw, _ := recordedAgreement(t)
	if !bytes.Equal(output.Bytes(), raw) {
		t.Error("measured agreement differs from attribute-agreement.json; regenerate it (see attribute-agreement.md)")
	}
	var measured agreementReport
	if err := json.Unmarshal(output.Bytes(), &measured); err != nil {
		t.Fatal("measured agreement could not be decoded")
	}
	for _, corpus := range measured.Corpora[2:] {
		checkAgreementInvariants(t, corpus)
		for _, axis := range corpus.Axes {
			for _, outcome := range axis.Implementations {
				t.Logf("%s %s %s: %d/%d", corpus.ID, axis.Axis, outcome.Implementation, outcome.Matching, axis.Assertions)
			}
		}
	}
}

// checkAgreementInvariants requires every assertion of every axis to be
// accounted for exactly once, every OPN-019 axis to be present, and the
// runtime parser to agree fully wherever the floors require it.
func checkAgreementInvariants(t *testing.T, corpus agreementCorpus) {
	t.Helper()
	entries := 0
	for _, count := range corpus.Entries {
		entries += count
	}
	if entries != corpus.Cases {
		t.Errorf("%s: entries sum to %d, want %d cases", corpus.ID, entries, corpus.Cases)
	}
	seen := map[string]bool{}
	for index, axis := range corpus.Axes {
		seen[axis.Axis] = true
		if index < len(requiredAxes) && (axis.Axis != requiredAxes[index].axis || axis.RequiredBy != requiredAxes[index].source) {
			t.Errorf("%s: axis %d is %s, want %s", corpus.ID, index, axis.Axis, requiredAxes[index].axis)
		}
		wantStatus := statusMeasured
		if axis.Assertions == 0 {
			wantStatus = statusNoReference
		}
		if axis.Status != wantStatus {
			t.Errorf("%s %s: status %s, want %s", corpus.ID, axis.Axis, axis.Status, wantStatus)
		}
		if len(axis.Implementations) != 2 || axis.Implementations[0].Implementation != "stock-rls" ||
			axis.Implementations[1].Implementation != "runtime-"+corpus.Kind {
			t.Fatalf("%s %s: unexpected implementations", corpus.ID, axis.Axis)
		}
		for _, outcome := range axis.Implementations {
			accounted := outcome.Matching + outcome.Mismatching + outcome.Invalid
			for _, gap := range outcome.Unsupported {
				if gap.Axis != axis.Axis || gap.Count < 1 {
					t.Errorf("%s %s: invalid gap %+v", corpus.ID, axis.Axis, gap)
				}
				accounted += gap.Count
			}
			if accounted != axis.Assertions {
				t.Errorf("%s %s %s: %d outcomes for %d assertions", corpus.ID, axis.Axis, outcome.Implementation, accounted, axis.Assertions)
			}
		}
		if runtime := axis.Implementations[1]; runtime.Matching != axis.Assertions {
			t.Errorf("%s %s: runtime %d/%d; the runtime floors require every assertion", corpus.ID, axis.Axis, runtime.Matching, axis.Assertions)
		}
	}
	for _, required := range requiredAxes {
		if !seen[required.axis] {
			t.Errorf("%s: missing required axis %s", corpus.ID, required.axis)
		}
	}
	for _, overall := range corpus.Overall {
		if overall.ParseErrors != 0 {
			t.Errorf("%s %s: %d parse errors", corpus.ID, overall.Implementation, overall.ParseErrors)
		}
	}
}

func TestAgreementRejectsUnpinnedExport(t *testing.T) {
	directory := t.TempDir()
	for _, name := range []string{"radarr-movie.json", "sonarr-tv.json"} {
		source := filepath.Join(agreementFixtures, map[string]string{"radarr-movie.json": "movie.json", "sonarr-tv.json": "tv.json"}[name])
		raw, err := os.ReadFile(source)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(directory, name), raw, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	inputs, err := arrInputs(agreementFixtures, directory, agreementManifest)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := buildAgreement(runtimeProjection, inputs); err == nil || !strings.Contains(err.Error(), "SHA-256") {
		t.Fatalf("unpinned export accepted: %v", err)
	}
}

func TestAgreementUnsupportedReasons(t *testing.T) {
	corpus := releaseparser.Corpus{
		ID: "agreement-reasons", Kind: "movie",
		Cases: []releaseparser.Case{
			{ID: "title", Title: "Synthetic.Movie.2024.1080p.WEB-DL.x264-GROUP", Attributes: releaseparser.Axes{
				"hardcoded_subs": json.RawMessage(`null`),
			}},
			{ID: "folder", Title: "Synthetic Movie (2024)", Hints: releaseparser.Hints{Entry: releaseparser.EntryFolder},
				Attributes: releaseparser.Axes{"source": json.RawMessage(`null`)}},
		},
	}
	result := scoreAgreement(runtimeProjection, corpus, strings.Repeat("0", 64), "test")
	gaps := map[string][]coverageGap{}
	for _, axis := range result.Axes {
		gaps[axis.Axis] = axis.Implementations[0].Unsupported
	}
	if want := []coverageGap{{"hardcoded_subs", reasonAxisNotImplemented, 1}}; !reflect.DeepEqual(gaps["hardcoded_subs"], want) {
		t.Errorf("hardcoded_subs gaps %+v, want %+v", gaps["hardcoded_subs"], want)
	}
	if want := []coverageGap{{"source", reasonEntryNotTitle, 1}}; !reflect.DeepEqual(gaps["source"], want) {
		t.Errorf("source gaps %+v, want %+v", gaps["source"], want)
	}
	if result.Entries["title"] != 1 || result.Entries["folder"] != 1 {
		t.Errorf("entries %+v", result.Entries)
	}
	for _, axis := range result.Axes[:len(requiredAxes)] {
		if axis.Axis == "source" {
			continue
		}
		if axis.Assertions != 0 || axis.Status != statusNoReference {
			t.Errorf("%s: %d assertions, status %s", axis.Axis, axis.Assertions, axis.Status)
		}
	}
}
