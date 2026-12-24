//go:build !windows

package libraryadoption

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestScanEmbeddedMovieIDs(t *testing.T) {
	data, err := os.ReadFile("testdata/embedded.mp4")
	if err != nil {
		t.Fatal(err)
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	const name = "Embedded Movie (2024).mp4"
	if err := os.WriteFile(filepath.Join(root, name), data, 0444); err != nil {
		t.Fatal(err)
	}
	library, err := Open(t.Context(), []string{root})
	if err != nil {
		t.Fatal(err)
	}
	scan, err := library.Scan(t.Context())
	if err != nil || len(scan.Candidates) != 1 {
		t.Fatalf("embedded scan: %+v, %v", scan, err)
	}
	movie := scan.Candidates[0]
	if movie.Match != "external_id" || !slices.Equal(movie.ExternalIDs, []string{"tmdb:987654321", "imdb:tt9900123"}) {
		t.Fatalf("embedded identity: %+v", movie)
	}
	if got := mp4IDs(bytes.NewReader(data[:len(data)/2]), int64(len(data)/2)); len(got) != 0 {
		t.Fatalf("truncated movie returned IDs %v", got)
	}
	if err := os.WriteFile(filepath.Join(root, "movie.nfo"), []byte(`<movie><uniqueid type="tmdb">123</uniqueid></movie>`), 0444); err != nil {
		t.Fatal(err)
	}
	scan, err = library.Scan(t.Context())
	if err != nil || len(scan.Candidates) != 1 || !slices.Equal(scan.Candidates[0].ExternalIDs, []string{"tmdb:123"}) {
		t.Fatalf("NFO did not take precedence: %+v, %v", scan, err)
	}
}
