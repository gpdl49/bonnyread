//go:build !windows

package placement

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"
)

func TestPackPublishRechecksPreparedPlacement(t *testing.T) {
	for _, scenario := range []string{"foreign destination", "changed replay stage"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := t.Context()
			downloads, library := t.TempDir(), t.TempDir()
			source := "episode.mkv"
			content := []byte("synthetic episode")
			if err := os.WriteFile(filepath.Join(downloads, source), content, 0600); err != nil {
				t.Fatal(err)
			}
			roots, err := OpenDownloads(downloads)
			if err != nil {
				t.Fatal(err)
			}
			defer roots.Close()
			root, err := OpenLibrary(library)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			fingerprint, err := roots.Inspect(ctx, source)
			if err != nil {
				t.Fatal(err)
			}
			effect := Effect{Source: source, Destination: filepath.Join("season", source), Fingerprint: fingerprint}
			target, err := OpenPackTarget(root, effect.Destination)
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()

			id := uuid.New()
			stage := packStage(id)
			if scenario == "changed replay stage" {
				if err := target.WriteFile(stage, content, 0600); err != nil {
					t.Fatal(err)
				}
			}
			prepared, err := roots.PreparePack(ctx, target, id, effect)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := prepared.Close(); err != nil {
					t.Error(err)
				}
			}()
			switch scenario {
			case "foreign destination":
				if err := target.WriteFile(source, content, 0600); err != nil {
					t.Fatal(err)
				}
			case "changed replay stage":
				if err := target.WriteFile(stage, []byte("changed episode!!"), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if err := prepared.Publish(ctx, root); !errors.Is(err, ErrConflict) {
				t.Fatalf("publish returned %v, want conflict", err)
			}
			missing := stage
			if scenario == "changed replay stage" {
				missing = source
			}
			if _, err := target.Lstat(missing); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("unexpected link %s: %v", missing, err)
			}
		})
	}
}
