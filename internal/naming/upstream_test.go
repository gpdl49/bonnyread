package naming

import (
	"reflect"
	"strings"
	"testing"
)

// TestPublishedPresets renders the movie naming presets published by
// TRaSH-Guides, Dictionarry and Radarr itself (testdata/presets.json records
// the commits). Every preset must be accepted by Validate.
func TestPublishedPresets(t *testing.T) {
	var fixture struct {
		Sources []map[string]string `json:"sources"`
		Presets []struct {
			Name     string `json:"name"`
			Source   string `json:"source"`
			Key      string `json:"key"`
			Slot     Slot   `json:"slot"`
			Template string `json:"template"`
			Examples []struct {
				Name           string           `json:"name"`
				Extension      string           `json:"extension"`
				Movie          fixtureMovie     `json:"movie"`
				UpstreamResult string           `json:"upstream_result"`
				WantPath       string           `json:"want_path"`
				WantWarnings   []fixtureWarning `json:"want_warnings"`
				Note           string           `json:"note"`
			} `json:"examples"`
		} `json:"presets"`
	}
	loadFixture(t, "presets.json", &fixture)
	if len(fixture.Presets) == 0 {
		t.Fatal("no presets")
	}
	for _, preset := range fixture.Presets {
		t.Run(preset.Name, func(t *testing.T) {
			if issues := Validate(preset.Template, preset.Slot); len(issues) != 0 {
				t.Errorf("Validate(%q) = %+v", preset.Template, issues)
			}
			for _, example := range preset.Examples {
				ctx := Context{Slot: preset.Slot, Extension: example.Extension, Movie: example.Movie.movie()}
				path, warnings := Render(preset.Template, ctx)
				if path != example.WantPath {
					t.Errorf("%s: path = %q, want %q", example.Name, path, example.WantPath)
				}
				var want []Warning
				for _, w := range example.WantWarnings {
					want = append(want, Warning(w))
				}
				if !reflect.DeepEqual(warnings, want) {
					t.Errorf("%s: warnings = %+v, want %+v", example.Name, warnings, want)
				}
				checkSafe(t, path, warnings)
			}
		})
	}
}

// TestRadarrUpstream runs the test tables of Radarr's FileNameBuilder
// (testdata/radarr_upstream.json records the commit). Render must give
// Radarr's result, except for the cases in radarrDivergences.
func TestRadarrUpstream(t *testing.T) {
	var fixture struct {
		Source map[string]string `json:"source"`
		Cases  []struct {
			Name     string `json:"name"`
			Slot     Slot   `json:"slot"`
			Template string `json:"template"`
			Options  struct {
				Colon   ColonMode   `json:"colon"`
				Illegal IllegalMode `json:"illegal"`
			} `json:"options"`
			Movie          fixtureMovie `json:"movie"`
			UpstreamResult string       `json:"upstream_result"`
			Note           string       `json:"note"`
		} `json:"cases"`
		Skipped []map[string]string `json:"skipped"`
	}
	loadFixture(t, "radarr_upstream.json", &fixture)
	if len(fixture.Cases) == 0 {
		t.Fatal("no cases")
	}
	seen := map[string]bool{}
	for _, c := range fixture.Cases {
		seen[c.Name] = true
		t.Run(c.Name, func(t *testing.T) {
			want := c.UpstreamResult
			divergence, diverges := radarrDivergences[c.Name]
			if diverges {
				want = divergence.want
			}
			ctx := Context{Slot: c.Slot, Options: Options{Colon: c.Options.Colon, Illegal: c.Options.Illegal}, Movie: c.Movie.movie()}
			path, warnings := Render(c.Template, ctx)
			checkSafe(t, path, warnings)
			// Radarr marks a cut with "...", Render with "…".
			if !diverges {
				path = strings.ReplaceAll(path, ellipsis, "...")
			}
			if path != want {
				t.Errorf("Render(%q) = %q %+v, want %q (Radarr: %q)", c.Template, path, warnings, want, c.UpstreamResult)
			}
			if diverges && want == c.UpstreamResult {
				t.Errorf("listed as a divergence but agrees with Radarr")
			}
		})
	}
	for name := range radarrDivergences {
		if !seen[name] {
			t.Errorf("radarrDivergences has %q, which is not a case", name)
		}
	}
}
