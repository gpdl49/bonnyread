package placement

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/sys/windows"
)

func TestWindowsPlacementReadsRegularFiles(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "source.mp4"), []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	roots, err := OpenDownloads(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer roots.Close()

	got, err := roots.Inspect(t.Context(), "source.mp4")
	want := Fingerprint{Size: 7, SHA256: "f16d05ec6b29248d2c61adb1e9263f78e4f7bace1b955014a2d17872cfe4064d"}
	if err != nil || got != want {
		t.Fatalf("inspect = %+v, %v; want %+v", got, err, want)
	}
	for _, name := range []string{"source.mp4:stream", "source.mp4.", "source.mp4 ", "NUL", "."} {
		if file, err := openRegularFile(roots.downloads, name); err == nil {
			file.Close()
			t.Errorf("accepted invalid filename %q", name)
		}
	}
}

func TestWindowsPlacementDoesNotFollowReparsePoint(t *testing.T) {
	dir := t.TempDir()
	source := filepath.Join(dir, "source.mp4")
	if err := os.WriteFile(source, []byte("fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(source, filepath.Join(dir, "alias.mp4")); err != nil {
		if errors.Is(err, windows.ERROR_PRIVILEGE_NOT_HELD) {
			t.Skip("creating symlinks requires Windows Developer Mode or SeCreateSymbolicLinkPrivilege")
		}
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	// Exercise the rooted open itself, as the path could become a reparse
	// point after the caller has checked it with Lstat.
	if file, err := openRegularFile(root, "alias.mp4"); err == nil {
		file.Close()
		t.Fatal("opened reparse point as a regular file")
	}
}

func junction(t *testing.T, link, target string) {
	t.Helper()
	if out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink /J: %v: %s", err, out)
	}
}

func TestWindowsLibraryPathRules(t *testing.T) {
	for path, want := range map[string]bool{
		`C:\Movies`:             true,
		`C:\Media\Movies`:       true,
		`\\nas\movies`:          true,
		`\\nas\movies\4K`:       true,
		`C:\`:                   false,
		`C:`:                    false,
		`C:Movies`:              false,
		`C:/Movies`:             false,
		`\Movies`:               false,
		`\\nas\movies\`:         false,
		`\\?\C:\Movies`:         false,
		`\\.\C:\Movies`:         false,
		`\\?\UNC\nas\movies\4K`: false,
		`C:\Movies.`:            false,
		`C:\Movies `:            false,
		`C:\Movies:alternate`:   false,
		`C:\NUL\Movies`:         false,
		`C:\Media\..\Movies`:    false,
		`C:\Media\.\Movies`:     false,
		`C:\Media\\Movies`:      false,
	} {
		if got := CanonicalLibraryPath(path); got != want {
			t.Errorf("CanonicalLibraryPath(%q) = %v, want %v", path, got, want)
		}
	}

	base := canonicalTempDir(t)
	real := filepath.Join(base, "real")
	createDirectory(t, filepath.Join(real, "child"))
	link := filepath.Join(base, "junction")
	junction(t, link, real)
	for _, path := range []string{link, filepath.Join(link, "child")} {
		if root, err := OpenLibrary(path); err == nil {
			root.Close()
			t.Errorf("opened library through junction %q", path)
		}
		if err := RealDirectoryPath(path); err == nil {
			t.Errorf("RealDirectoryPath(%q) accepted a junction", path)
		}
	}
	if err := RealDirectoryPath(real); err != nil {
		t.Fatal(err)
	}
	if err := DirectoryWritable(real); err != nil {
		t.Fatalf("DirectoryWritable: %v", err)
	}
	root, err := OpenLibrary(real)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if free, err := AvailableBytes(root); err != nil || free == nil || *free <= 0 {
		t.Fatalf("AvailableBytes = %v, %v", free, err)
	}
	marker := uuid.New()
	if err := CreateMarker(root, marker); err != nil {
		t.Fatalf("CreateMarker: %v", err)
	}
	if err := VerifyMarker(root, marker); err != nil {
		t.Fatal(err)
	}
}

func TestWindowsCommitCopiesAndHardlinks(t *testing.T) {
	for _, preferHardlink := range []bool{false, true} {
		t.Run(map[bool]string{false: "copy", true: "hardlink"}[preferHardlink], func(t *testing.T) {
			base := canonicalTempDir(t)
			downloads, library := filepath.Join(base, "downloads"), filepath.Join(base, "library")
			// Exceed MAX_PATH below the library root.
			destination := filepath.Join(strings.Repeat("d", 120), strings.Repeat("e", 120), "movie.mp4")
			createDirectory(t, downloads)
			createDirectory(t, library)
			writeFile(t, filepath.Join(downloads, "source.mp4"), "fixture")
			roots, err := Open(downloads, library)
			if err != nil {
				t.Fatal(err)
			}
			defer roots.Close()
			fingerprint, err := roots.Inspect(t.Context(), "source.mp4")
			if err != nil {
				t.Fatal(err)
			}
			copies := 0
			effect := Effect{AttemptID: uuid.New(), ID: "fixture", Source: "source.mp4", Destination: destination,
				Fingerprint: fingerprint, Mutates: !preferHardlink, BeforeCopy: func(*os.Root) error { copies++; return nil }}
			wantMethod := map[bool]Method{false: MethodCopy, true: MethodHardlink}[preferHardlink]
			for range 2 {
				transfer, err := roots.Commit(t.Context(), effect)
				if err != nil {
					t.Fatal(err)
				}
				if transfer.Method != wantMethod {
					t.Fatalf("method = %q, want %q", transfer.Method, wantMethod)
				}
			}
			if want := map[bool]int{false: 1, true: 0}[preferHardlink]; copies != want {
				t.Fatalf("copies = %d, want %d", copies, want)
			}
			placed := filepath.Join(library, destination)
			if got, err := os.ReadFile(placed); err != nil || string(got) != "fixture" {
				t.Fatalf("placed %q, %v", got, err)
			}
			from, fromErr := os.Stat(filepath.Join(downloads, "source.mp4"))
			to, toErr := os.Stat(placed)
			if fromErr != nil || toErr != nil || os.SameFile(from, to) != preferHardlink {
				t.Fatalf("unexpected file identity: %v, %v", fromErr, toErr)
			}
			entries, err := os.ReadDir(filepath.Dir(placed))
			if err != nil || len(entries) != 1 {
				t.Fatalf("staging entries remain: %v, %v", entries, err)
			}
		})
	}
}

// A library reached over SMB is another device to the local download root,
// so a preferred hardlink falls back to a verified copy.
func TestWindowsHardlinkFallsBackAcrossDevices(t *testing.T) {
	base := canonicalTempDir(t)
	downloads, local := filepath.Join(base, "downloads"), filepath.Join(base, "library")
	createDirectory(t, downloads)
	createDirectory(t, local)
	writeFile(t, filepath.Join(downloads, "source.mp4"), "fixture")
	volume := filepath.VolumeName(local)
	if len(volume) != 2 {
		t.Skip("not a drive-letter path")
	}
	library, err := filepath.EvalSymlinks(`\\localhost\` + volume[:1] + `$` + local[2:])
	if err != nil {
		t.Skipf("administrative share unavailable: %v", err)
	}
	roots, err := Open(downloads, library)
	if err != nil {
		t.Fatalf("UNC library %q: %v", library, err)
	}
	defer roots.Close()
	fingerprint, err := roots.Inspect(t.Context(), "source.mp4")
	if err != nil {
		t.Fatal(err)
	}
	copies := 0
	effect := Effect{AttemptID: uuid.New(), ID: "fixture", Source: "source.mp4", Destination: "movie.mp4",
		Fingerprint: fingerprint, BeforeCopy: func(*os.Root) error { copies++; return nil }}
	if transfer, err := roots.Commit(t.Context(), effect); err != nil || transfer.Method != MethodCopy {
		t.Fatalf("commit = %+v, %v", transfer, err)
	}
	if copies != 1 {
		t.Fatalf("copies = %d, want 1", copies)
	}
	if got, err := os.ReadFile(filepath.Join(local, "movie.mp4")); err != nil || string(got) != "fixture" {
		t.Fatalf("placed %q, %v", got, err)
	}
}

func TestWindowsPackPublishAndClean(t *testing.T) {
	ctx := t.Context()
	downloads, libraryPath := canonicalTempDir(t), canonicalTempDir(t)
	const source = "episode.mkv"
	writeFile(t, filepath.Join(downloads, source), "synthetic episode")
	roots, err := OpenDownloads(downloads)
	if err != nil {
		t.Fatal(err)
	}
	defer roots.Close()
	library, err := OpenLibrary(libraryPath)
	if err != nil {
		t.Fatal(err)
	}
	defer library.Close()
	fingerprint, err := roots.Inspect(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	effect := Effect{Source: source, Destination: filepath.Join("Season 01", source), Fingerprint: fingerprint}
	if err := CheckPackDestination(library, effect.Destination); err != nil {
		t.Fatal(err)
	}
	target, err := OpenPackTarget(library, effect.Destination)
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	id := uuid.New()
	prepared, err := roots.PreparePack(ctx, target, id, effect)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepared.Publish(ctx, library); err != nil {
		t.Fatal(err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatal(err)
	}
	placed, err := target.Lstat(source)
	if err != nil {
		t.Fatal(err)
	}
	staged, err := target.Lstat(packStage(id))
	if err != nil || !os.SameFile(placed, staged) {
		t.Fatalf("journal stage is not linked to the destination: %v", err)
	}
	if err := CleanPack(library, id, effect.Destination); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(libraryPath, "Season 01"))
	if err != nil || len(entries) != 1 || entries[0].Name() != source {
		t.Fatalf("entries after clean: %v, %v", entries, err)
	}
	if got, err := os.ReadFile(filepath.Join(libraryPath, effect.Destination)); err != nil || string(got) != "synthetic episode" {
		t.Fatalf("placed %q, %v", got, err)
	}
}
