package feed

import (
	"os"
	"testing"
)

// TestPinnedArchive checks the real pinned feed when a downloaded tarball is
// supplied: BONNYREAD_CARDIGANN_ARCHIVE=/path/to/Indexers-<commit>.tar.gz.
// The archive is never committed (ACQ-036, ACQ-038). Ported from the closed
// duplicate PR #188.
func TestPinnedArchive(t *testing.T) {
	path := os.Getenv("BONNYREAD_CARDIGANN_ARCHIVE")
	if path == "" {
		t.Skip("BONNYREAD_CARDIGANN_ARCHIVE not set")
	}
	const tree = "5bf55e6be5285eddc48cfbaccc5ff4a5c0da8800" // definitions.DefaultPin
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	files, err := Extract(f, "definitions/v11")
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(files, tree); err != nil {
		t.Fatal(err)
	}
	var report Report
	for _, file := range files {
		if IsDefinition(file.Name) {
			result := Validate(file.Name, file.Data)
			report.Add(result)
			if !result.Valid {
				t.Errorf("%s: %v", file.Name, result.Errors)
			}
		}
	}
	t.Logf("%d files, %d definitions, %d valid", len(files), report.Definitions, report.Valid)
}
