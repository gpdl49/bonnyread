package naming

import (
	"fmt"
	"slices"
	"strings"
	"testing"
)

func TestBuiltInMovieImportSpelling(t *testing.T) {
	for _, title := range []string{
		"Lantern Harbor", "Amélie", "Cafe\u0301 Society", "七人の侍",
		"Mission: Impossible", "Who Am I?", "Mr.  Smith -- Returns []", ".Hidden",
		"CON", "  The Film  ", strings.Repeat("a", 244),
	} {
		t.Run(title, func(t *testing.T) {
			movie := Movie{Title: title, Year: 2024, OriginalReleaseTitle: "../Spoof (1900).exe", OriginalFilename: "NUL.mkv"}
			path, warnings := RenderBuiltInMovie(movie, ".mp4")
			stem := fmt.Sprintf("%s (%d)", title, movie.Year)
			if path != stem+"/"+stem+".mp4" || len(warnings) != 0 {
				t.Fatalf("built-in path = %q, warnings = %v", path, warnings)
			}
		})
	}
}

func TestBuiltInMovieImportRefusesUnsafePaths(t *testing.T) {
	for _, title := range []string{"", "../Escape", "Folder/Title", "/Absolute", `Folder\Title`, "NUL\x00", "invalid\xff", strings.Repeat("a", 245)} {
		t.Run(title, func(t *testing.T) {
			path, warnings := RenderBuiltInMovie(Movie{Title: title, Year: 2024}, ".mp4")
			if path != "" || !slices.ContainsFunc(warnings, func(w Warning) bool { return w.Code == CodeEmptyPath }) {
				t.Fatalf("built-in path = %q, warnings = %v", path, warnings)
			}
		})
	}
}
