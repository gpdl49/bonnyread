//go:build !windows

package libraryadoption

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

func TestSingleMovieSidecars(t *testing.T) {
	const movie = "Lantern Harbor (2024) [1080p].mp4"
	files := map[string]string{
		movie:                                     "movie bytes",
		"Lantern Harbor (2024)-trailer.mp4":       "trailer",
		"sample.mkv":                              "sample",
		"Extras/deleted scene.mov":                "extra",
		"Samples/preview.mkv":                     "sample",
		"Lantern Harbor (2024).en.srt":            "subtitle",
		"catalog entry.nfo":                       "<movie><title>Lantern Harbor</title></movie>",
		"cover.png":                               "image",
		"Subs/another name.en.forced.srt":         "forced subtitle",
		"Subs/another name.eng.sdh.ass":           "SDH subtitle",
		"Subs/subtitle-preview.mp4":               "unrelated video",
		"Subtitles/another name.pt-BR.HI.vtt":     "HI subtitle",
		"Subtitles/another name.hi.forced.srt":    "HI and forced subtitle",
		"Subtitles/another name.srt":              "unknown language",
		"Subtitles/lantern metadata.nfo":          "<movie><year>2024</year></movie>",
		"Subtitles/art.jpg":                       "image in subtitle directory",
		"Subtitles/nested/unrelated subtitle.srt": "outside the conventional folder",
	}
	root := sidecarFixture(t, files)
	before := make(map[string]os.FileInfo, len(files))
	for path := range files {
		info, err := os.Stat(filepath.Join(root, path))
		if err != nil {
			t.Fatal(err)
		}
		before[path] = info
	}
	lib := openSidecarFixture(t, root)
	first := scanSidecarFixture(t, lib)
	if len(first.Candidates) != 1 || len(first.Issues) != 0 || first.Candidates[0].Path != movie {
		t.Fatalf("unexpected scan: %+v", first)
	}
	candidate := first.Candidates[0]
	want := []Extra{
		{Path: "Lantern Harbor (2024).en.srt", Kind: "subtitle", Managed: true, Language: "en"},
		{Path: "catalog entry.nfo", Kind: "nfo"},
		{Path: "cover.png", Kind: "image"},
		{Path: "Subs/another name.en.forced.srt", Kind: "subtitle", Managed: true, Language: "en", Forced: true},
		{Path: "Subs/another name.eng.sdh.ass", Kind: "subtitle", Managed: true, Language: "en", HearingImpaired: true},
		{Path: "Subtitles/another name.hi.forced.srt", Kind: "subtitle", Managed: true, Language: "und", Forced: true, HearingImpaired: true},
		{Path: "Subtitles/another name.pt-BR.HI.vtt", Kind: "subtitle", Managed: true, Language: "pt-BR", HearingImpaired: true},
		{Path: "Subtitles/another name.srt", Kind: "subtitle", Managed: true, Language: "und"},
		{Path: "Subtitles/art.jpg", Kind: "image"},
		{Path: "Subtitles/lantern metadata.nfo", Kind: "nfo"},
	}
	if !slices.Equal(candidate.Extras, want) {
		t.Fatalf("extras = %+v, want %+v", candidate.Extras, want)
	}
	if !lib.Current(t.Context(), candidate) {
		t.Fatal("unchanged candidate with nested sidecars failed revalidation")
	}
	if again := scanSidecarFixture(t, lib); !reflect.DeepEqual(first, again) {
		t.Fatalf("repeat scan changed: %+v / %+v", first, again)
	}
	for path, wantBytes := range files {
		full := filepath.Join(root, path)
		info, err := os.Stat(full)
		if err != nil {
			t.Fatal(err)
		}
		if !os.SameFile(before[path], info) || !before[path].ModTime().Equal(info.ModTime()) || before[path].Mode() != info.Mode() {
			t.Errorf("scan replaced %s or changed its mode or mtime", path)
		}
		got, err := os.ReadFile(full)
		if err != nil || string(got) != wantBytes {
			t.Errorf("scan changed %s bytes: %q, %v", path, got, err)
		}
	}
	if err := os.Remove(filepath.Join(root, "Subs/another name.en.forced.srt")); err != nil {
		t.Fatal(err)
	}
	if lib.Current(t.Context(), candidate) {
		t.Fatal("missing nested sidecar should invalidate the candidate")
	}
}

func TestMultipleMovieSidecars(t *testing.T) {
	root := sidecarFixture(t, map[string]string{
		"Lantern (2024).mp4":                            "movie",
		"Lantern (2024).Extended.mkv":                   "another cut",
		"Spark (2021).mkv":                              "movie",
		"Spark (2021).mp4":                              "another movie with the same stem",
		"Lantern (2024).en.forced.srt":                  "forced subtitle",
		"Lantern (2024).Extended-fanart.jpg":            "image",
		"Lantern (2024).Extended.nfo":                   "<movie/>",
		"Subtitles/Lantern (2024).Extended.eng.sdh.srt": "SDH subtitle",
		"Spark (2021).en.srt":                           "ambiguous subtitle",
		"Subs/unmatched.en.srt":                         "unmatched subtitle",
		"poster.jpg":                                    "unmatched image",
		"movie.nfo":                                     "<movie/>",
	})
	scan := scanSidecarFixture(t, openSidecarFixture(t, root))
	if len(scan.Candidates) != 4 {
		t.Fatalf("unexpected candidates: %+v", scan.Candidates)
	}
	want := map[string][]Extra{
		"Lantern (2024).mp4": {
			{Path: "Lantern (2024).en.forced.srt", Kind: "subtitle", Managed: true, Language: "en", Forced: true},
		},
		"Lantern (2024).Extended.mkv": {
			{Path: "Lantern (2024).Extended-fanart.jpg", Kind: "image"},
			{Path: "Lantern (2024).Extended.nfo", Kind: "nfo"},
			{Path: "Subtitles/Lantern (2024).Extended.eng.sdh.srt", Kind: "subtitle", Managed: true, Language: "en", HearingImpaired: true},
		},
	}
	for _, candidate := range scan.Candidates {
		if !slices.Equal(candidate.Extras, want[candidate.Path]) {
			t.Errorf("%s extras = %+v, want %+v", candidate.Path, candidate.Extras, want[candidate.Path])
		}
	}
	wantIssues := []string{"Spark (2021).en.srt", "Subs/unmatched.en.srt", "movie.nfo", "poster.jpg"}
	var paths []string
	for _, issue := range scan.Issues {
		if issue.Code != "unassociated_sidecar" || issue.RootID != scan.Candidates[0].RootID {
			t.Errorf("unexpected review issue: %+v", issue)
		}
		paths = append(paths, issue.Path)
	}
	slices.Sort(paths)
	if !slices.Equal(paths, wantIssues) {
		t.Fatalf("issue paths = %v, want %v", paths, wantIssues)
	}
}

func TestSidecarSymlinksStayOutsideAssociation(t *testing.T) {
	first := sidecarFixture(t, map[string]string{
		"Film (2024).mp4":   "movie",
		"Subs/local.en.srt": "local subtitle",
	})
	second := sidecarFixture(t, map[string]string{
		"Film (2024).mp4":     "other movie",
		"Film (2024).eng.srt": "other movie subtitle",
		"Subs/local.en.srt":   "other local subtitle",
	})
	for link, target := range map[string]string{
		"Subtitles":          "Subs",
		"matched.en.srt":     "Film (2024).eng.srt",
		"Subs/linked.en.srt": "Film (2024).eng.srt",
		"linked.mkv":         "Film (2024).mp4",
	} {
		if err := os.Symlink(filepath.Join(second, target), filepath.Join(first, link)); err != nil {
			t.Fatal(err)
		}
	}
	lib := openSidecarFixture(t, first, second)
	scan := scanSidecarFixture(t, lib)
	if len(scan.Candidates) != 2 {
		t.Fatalf("unexpected candidates: %+v", scan.Candidates)
	}
	for _, candidate := range scan.Candidates {
		want := []Extra{{Path: "Subs/local.en.srt", Kind: "subtitle", Managed: true, Language: "en"}}
		if candidate.Folder == second {
			want = append([]Extra{{Path: "Film (2024).eng.srt", Kind: "subtitle", Managed: true, Language: "en"}}, want...)
		}
		if !slices.Equal(candidate.Extras, want) || !lib.Current(t.Context(), candidate) {
			t.Errorf("unexpected sidecars retained for %s: %+v", candidate.Folder, candidate.Extras)
		}
	}
	wantPaths := []string{"Subs/linked.en.srt", "Subtitles", "linked.mkv", "matched.en.srt"}
	var paths []string
	for _, issue := range scan.Issues {
		if issue.Code != "symlink" || issue.RootID != lib.roots[0].id {
			t.Errorf("unexpected review issue: %+v", issue)
		}
		paths = append(paths, issue.Path)
	}
	slices.Sort(paths)
	if !slices.Equal(paths, wantPaths) {
		t.Fatalf("issue paths = %v, want %v", paths, wantPaths)
	}
}

func sidecarFixture(t *testing.T, files map[string]string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for path, bytes := range files {
		full := filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(bytes), 0444); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func openSidecarFixture(t *testing.T, roots ...string) *Library {
	t.Helper()
	lib, err := Open(t.Context(), roots)
	if err != nil {
		t.Fatal(err)
	}
	return lib
}

func scanSidecarFixture(t *testing.T, lib *Library) Result {
	t.Helper()
	result, err := lib.Scan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return result
}
