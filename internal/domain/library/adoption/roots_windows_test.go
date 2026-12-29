package libraryadoption

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func canonicalTemp(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func junction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
}

func mkdir(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0755); err != nil {
		t.Fatal(err)
	}
}

func write(t *testing.T, path, content string) {
	t.Helper()
	mkdir(t, filepath.Dir(path))
	if err := os.WriteFile(path, []byte(content), 0644); err != nil {
		t.Fatal(err)
	}
}

// uncAlias spells a local path through the administrative share, or skips.
func uncAlias(t *testing.T, path string) string {
	t.Helper()
	volume := filepath.VolumeName(path)
	if len(volume) != 2 {
		t.Skip("not a drive-letter path")
	}
	unc := `\\localhost\` + volume[:1] + `$` + path[2:]
	if _, err := os.Stat(unc); err != nil {
		t.Skipf("administrative share unavailable: %v", err)
	}
	return unc
}

func TestWindowsRootSpellings(t *testing.T) {
	ctx := t.Context()
	base := canonicalTemp(t)
	root := filepath.Join(base, "Movies")
	mkdir(t, root)
	rejected := []string{
		strings.ToLower(root),
		strings.ToUpper(root),
		root + `\`,
		`\\?\` + root,
		strings.ReplaceAll(root, `\`, `/`),
		root + ".",
		root + ":stream",
	}
	if short, err := shortName(root); err == nil && short != root {
		rejected = append(rejected, short)
	}
	for _, path := range rejected {
		if path == root {
			continue
		}
		if _, err := Open(ctx, []string{path}); err == nil {
			t.Errorf("accepted non-canonical root %q", path)
		}
	}
	lib, err := Open(ctx, []string{root}, filepath.Join(base, "state"))
	if err != nil {
		t.Fatal(err)
	}
	// Protected and output paths compare case-insensitively.
	if _, err := Open(ctx, []string{root}, strings.ToUpper(filepath.Join(root, "state"))); err == nil {
		t.Error("accepted a protected path inside the root spelled in another case")
	}
	if err := lib.CheckWrite(ctx, strings.ToUpper(filepath.Join(root, "backup.db"))); err == nil {
		t.Error("allowed a write inside the root spelled in another case")
	}
	if err := lib.CheckWrite(ctx, filepath.Join(base, "state", "backup.db")); err != nil {
		t.Errorf("CheckWrite outside the root: %v", err)
	}
}

func shortName(path string) (string, error) {
	long, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	buffer := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetShortPathName(long, &buffer[0], uint32(len(buffer)))
	if err != nil {
		return "", err
	}
	return windows.UTF16ToString(buffer[:n]), nil
}

func TestWindowsJunctions(t *testing.T) {
	ctx := t.Context()
	base := canonicalTemp(t)
	real := filepath.Join(base, "real")
	mkdir(t, filepath.Join(real, "child"))
	link := filepath.Join(base, "junction")
	junction(t, link, real)
	for _, path := range []string{link, filepath.Join(link, "child")} {
		if _, err := Open(ctx, []string{path}); err == nil {
			t.Errorf("accepted root through junction %q", path)
		}
	}

	root := filepath.Join(base, "library")
	outside := filepath.Join(base, "outside")
	write(t, filepath.Join(root, "Film (2024)", "Film (2024).mkv"), "movie")
	write(t, filepath.Join(outside, "Other (2023).mkv"), "other movie")
	junction(t, filepath.Join(root, "linked"), outside)
	junction(t, filepath.Join(root, "Film (2024)", "Subs"), outside)
	lib, err := Open(ctx, []string{root}, filepath.Join(base, "state"))
	if err != nil {
		t.Fatal(err)
	}
	scan, err := lib.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Candidates) != 1 || scan.Candidates[0].Path != "Film (2024)/Film (2024).mkv" || len(scan.Candidates[0].Extras) != 0 {
		t.Fatalf("junction contents were scanned: %+v", scan)
	}
	var issues []string
	for _, issue := range scan.Issues {
		issues = append(issues, issue.Code+" "+issue.Path)
	}
	slices.Sort(issues)
	if want := []string{"symlink Film (2024)/Subs", "symlink linked"}; !slices.Equal(issues, want) {
		t.Fatalf("issues = %v, want %v", issues, want)
	}
	if !lib.Current(ctx, scan.Candidates[0]) {
		t.Fatal("candidate not current")
	}
}

func TestWindowsHardlinkedMovieExcluded(t *testing.T) {
	ctx := t.Context()
	base := canonicalTemp(t)
	root := filepath.Join(base, "library")
	movie := filepath.Join(root, "Film (2024).mkv")
	write(t, movie, "movie")
	mkdir(t, filepath.Join(base, "downloads"))
	if err := os.Link(movie, filepath.Join(base, "downloads", "seed.mkv")); err != nil {
		t.Fatal(err)
	}
	lib, err := Open(ctx, []string{root})
	if err != nil {
		t.Fatal(err)
	}
	scan, err := lib.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Candidates) != 0 || len(scan.Issues) != 1 || scan.Issues[0].Code != "excluded_alias" {
		t.Fatalf("hardlinked movie: %+v", scan)
	}
	// Open compares directories only; the scan reports the shared file.
	if _, err := Open(ctx, []string{root}, filepath.Join(base, "downloads")); err != nil {
		t.Fatalf("Open with a separate download directory: %v", err)
	}
}

func TestWindowsLongPaths(t *testing.T) {
	ctx := t.Context()
	base := canonicalTemp(t)
	root := filepath.Join(base, strings.Repeat("a", 120), strings.Repeat("b", 120))
	folder := filepath.Join(root, strings.Repeat("Long Title ", 10)+"(2024)")
	movie := filepath.Join(folder, strings.Repeat("Long Title ", 10)+"(2024).mkv")
	if len(movie) <= 400 {
		t.Fatalf("fixture path is only %d characters", len(movie))
	}
	write(t, movie, "movie")
	write(t, strings.TrimSuffix(movie, ".mkv")+".en.srt", "subtitle")
	lib, err := Open(ctx, []string{root}, filepath.Join(base, "state"))
	if err != nil {
		t.Fatal(err)
	}
	scan, err := lib.Scan(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(scan.Candidates) != 1 || len(scan.Candidates[0].Extras) != 1 || len(scan.Issues) != 0 {
		t.Fatalf("long-path scan: %+v", scan)
	}
	if scan.Candidates[0].Year != 2024 || !lib.Current(ctx, scan.Candidates[0]) {
		t.Fatalf("long-path candidate: %+v", scan.Candidates[0])
	}
	if err := lib.CheckWrite(ctx, filepath.Join(folder, "backup.db")); err == nil {
		t.Fatal("allowed a write inside a long root")
	}
}

func TestWindowsUNCAliases(t *testing.T) {
	ctx := t.Context()
	base := canonicalTemp(t)
	root := filepath.Join(base, "library")
	write(t, filepath.Join(root, "Film (2024).mkv"), "movie")
	state := filepath.Join(root, "state")
	mkdir(t, state)
	unc := uncAlias(t, state)
	// Path spellings differ; the volume serial and file ID must match.
	if _, err := Open(ctx, []string{root}, unc); err == nil {
		t.Fatal("accepted a protected directory inside the root through a UNC alias")
	}
	lib, err := Open(ctx, []string{root})
	if err != nil {
		t.Fatal(err)
	}
	if err := lib.CheckWrite(ctx, filepath.Join(unc, "backup.db")); err == nil {
		t.Fatal("allowed a write inside the root through a UNC alias")
	}

	share, err := filepath.EvalSymlinks(uncAlias(t, root))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	remote, err := Open(ctx, []string{share})
	if err != nil {
		t.Fatalf("UNC root %q: %v", share, err)
	}
	scan, err := remote.Scan(ctx)
	if err != nil || len(scan.Candidates) != 1 || !remote.Current(ctx, scan.Candidates[0]) {
		t.Fatalf("UNC scan: %+v, %v", scan, err)
	}
}
