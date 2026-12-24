package placement

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestPackPlacementWindowsRefusesBeforeMutation(t *testing.T) {
	const source = "episode.mkv"
	const content = "synthetic episode"
	downloads, libraryPath := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(downloads, source), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	roots, err := OpenDownloads(downloads)
	if err != nil {
		t.Fatal(err)
	}
	defer roots.Close()
	library, err := os.OpenRoot(libraryPath)
	if err != nil {
		t.Fatal(err)
	}
	defer library.Close()
	id := uuid.New()

	t.Run("commit", func(t *testing.T) {
		fingerprint, err := roots.Inspect(t.Context(), source)
		if err != nil {
			t.Fatal(err)
		}
		effect := Effect{
			Source: source, Destination: filepath.Join("new-season", source), Fingerprint: fingerprint,
		}
		if err := roots.CommitPack(t.Context(), library, id, effect); !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("CommitPack returned %v", err)
		}
		if _, err := library.Lstat("new-season"); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("CommitPack changed the destination directory: %v", err)
		}
	})

	t.Run("clean", func(t *testing.T) {
		stage := packStage(id)
		if err := library.WriteFile(source, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := library.Link(source, stage); err != nil {
			t.Fatal(err)
		}
		if err := CleanPack(library, id, source); !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("CleanPack returned %v", err)
		}
		placed, err := library.Lstat(source)
		if err != nil {
			t.Fatal(err)
		}
		staged, err := library.Lstat(stage)
		if err != nil || !os.SameFile(placed, staged) {
			t.Fatalf("CleanPack changed the staging link: %v", err)
		}
	})
}
