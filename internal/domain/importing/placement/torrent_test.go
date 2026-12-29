package placement

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestTorrentPlacementRetainsSource(t *testing.T) {
	forceFallback(t, MethodReflink)
	for _, crossDevice := range []bool{false, true} {
		name := "hardlink"
		if crossDevice {
			name = "cross-device-copy"
		}
		t.Run(name, func(t *testing.T) {
			base, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			download := filepath.Join(base, "downloads")
			library := filepath.Join(base, "library")
			if crossDevice {
				parent := os.Getenv("BONNYREAD_TEST_CROSS_DEVICE_DIR")
				if parent == "" {
					parent = "/dev/shm"
				}
				library, err = os.MkdirTemp(parent, "bonnyread-placement-")
				if err != nil {
					t.Skipf("cross-device temporary directory unavailable: %v", err)
				}
				t.Cleanup(func() { _ = os.RemoveAll(library) })
			}
			dir := filepath.Join(download, "bonnyread-movies", marker, "release", "disc")
			createDirectory(t, dir)
			createDirectory(t, library)
			payload := filepath.Join(dir, "source.mp4")
			writeFile(t, payload, "still seeding")
			writeFile(t, filepath.Join(dir, "readme.txt"), "ignored")
			roots, err := Open(download, library)
			if err != nil {
				t.Fatal(err)
			}
			defer roots.Close()
			content := filepath.Dir(dir)
			source, err := roots.TorrentFile(content, "bonnyread-movies", marker)
			if err != nil || filepath.Join(download, source) != payload {
				t.Fatalf("nested movie selection = %q (%v)", source, err)
			}
			if _, err := roots.TorrentFile(library, "bonnyread-movies", marker); err == nil {
				t.Fatal("content outside the download directory was accepted")
			}
			fingerprint, err := roots.Inspect(t.Context(), source)
			if err != nil {
				t.Fatal(err)
			}
			copies := 0
			effect := Effect{AttemptID: uuid.New(), ID: marker, Source: source, Destination: "movie.mp4", Fingerprint: fingerprint,
				BeforeCopy: func(*os.Root) error { copies++; return nil }}
			for range 2 {
				transfer, err := roots.Commit(t.Context(), effect)
				if err != nil {
					t.Fatal(err)
				}
				if want := map[bool]Method{false: MethodHardlink, true: MethodCopy}[crossDevice]; transfer.Method != want {
					t.Fatalf("method = %q, want %q", transfer.Method, want)
				}
			}
			if crossDevice && copies != 1 || !crossDevice && copies != 0 {
				t.Fatalf("copy gate called %d times", copies)
			}
			from, fromErr := os.Stat(payload)
			to, toErr := os.Stat(filepath.Join(library, effect.Destination))
			if fromErr != nil || toErr != nil || os.SameFile(from, to) == crossDevice {
				t.Fatalf("unexpected inode relationship: %v, %v", fromErr, toErr)
			}
			if _, err := os.Stat(filepath.Join(library, ".bonnyread-import-"+marker+"."+effect.AttemptID.String()+".part")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("staging file remains: %v", err)
			}
		})
	}
}
