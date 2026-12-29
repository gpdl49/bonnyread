package naming

import (
	"encoding/json"
	"io"
	"os"
	"regexp"
	"strings"
	"testing"
)

const sonarrNamingPin = "a8a82905e7cebad06a8414d84124cd13899abb89"

var sonarrCaseID = regexp.MustCompile(`^[A-Za-z0-9_]+\.[A-Za-z0-9_]+(?:/[0-9]+)?$`)

type sonarrCase struct {
	ID           string
	Pending      string
	Exception    string
	Skip         string
	Operation    string
	Options      Options
	Templates    TVTemplates
	TV           TV
	Season       int
	SeasonFolder bool `json:"season_folder"`
	Extension    string
	Expected     *string
	ExpectedBool *bool `json:"expected_bool"`
}

// TestSonarrUpstream reads generated fixtures from outside the worktree (D24).
// Diagnostics contain test identifiers and counts only, including on failures.
func TestSonarrUpstream(t *testing.T) {
	path, configured := os.LookupEnv("BONNYREAD_SONARR_NAMING_CASES")
	if !configured {
		t.Skip("set BONNYREAD_SONARR_NAMING_CASES with ./scripts/fetch-sonarr-naming to run the pinned Sonarr suite")
	}
	input, err := os.Open(path)
	if err != nil {
		t.Fatal("could not open the generated Sonarr naming suite")
	}
	defer input.Close()
	var suite struct {
		Commit string
		Cases  []sonarrCase
	}
	decoder := json.NewDecoder(input)
	decoder.DisallowUnknownFields()
	if decoder.Decode(&suite) != nil || decoder.Decode(new(any)) != io.EOF ||
		suite.Commit != sonarrNamingPin || len(suite.Cases) != 373 {
		t.Fatal("generated Sonarr fixture has an invalid schema, commit or case count")
	}

	seen := make(map[string]bool, len(suite.Cases))
	var passed, failed, pending, skipped, exceptions int
	for _, row := range suite.Cases {
		if !sonarrCaseID.MatchString(row.ID) || seen[row.ID] {
			t.Fatal("invalid or duplicate Sonarr fixture case identifier")
		}
		seen[row.ID] = true
		switch {
		case row.Pending != "" && row.Exception == "" && row.Skip == "" && row.Operation == "":
			t.Errorf("%s is pending", row.ID)
			pending++
		case row.Exception != "" && row.Pending == "" && row.Skip == "" && row.Operation == "":
			exceptions++
		case row.Skip != "" && row.Pending == "" && row.Exception == "" && row.Operation == "":
			skipped++
		case row.Operation != "" && row.Pending == "" && row.Exception == "" && row.Skip == "":
			if checkSonarrCase(row) {
				passed++
			} else {
				t.Errorf("%s failed", row.ID)
				failed++
			}
		default:
			t.Fatalf("%s: inconsistent case status", row.ID)
		}
	}
	if passed+failed == 0 {
		t.Fatal("generated Sonarr suite contains no runnable cases")
	}
	t.Logf("Sonarr naming: %d passed, %d failed, %d pending, %d skipped, %d exceptions (%d total)",
		passed, failed, pending, skipped, exceptions, len(suite.Cases))
}

func checkSonarrCase(row sonarrCase) bool {
	if row.Operation == "requires_absolute" {
		return row.ExpectedBool != nil && requiresAbsolute(row.Templates.FileAnime) == *row.ExpectedBool
	}
	if row.Expected == nil {
		return false
	}
	var path string
	switch row.Operation {
	case "file":
		path, _ = RenderTVFile(row.Templates, row.TV, row.Options, row.Extension)
	case "series_folder":
		path, _ = Render(row.Templates.ContainerFolder, Context{TV: &row.TV, Slot: SlotContainerFolder, Options: row.Options})
	case "season_folder":
		path, _ = RenderTVSubFolder(row.Templates, row.TV.Series, row.Season, row.Options)
	case "path":
		path, _ = RenderTVPath(row.Templates, row.TV, row.SeasonFolder, row.Options, row.Extension)
	case "clean":
		path, _ = Render("{Series Title}", Context{TV: &row.TV, Slot: SlotContainerFolder, Options: row.Options})
	default:
		return false
	}
	// Bonnyread uses U+2026 for shortening. Sonarr spells the mark with
	// three ASCII dots. Compare the remaining content exactly.
	return strings.ReplaceAll(path, ellipsis, "...") == *row.Expected
}
