package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/google/uuid"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
)

type spaceTestDownloader struct {
	downloader
	bytes int64
}

func (f *spaceTestDownloader) AvailableBytes(context.Context) (*int64, error) {
	return &f.bytes, nil
}

func TestImportSpaceRefusalAndPublishedReplay(t *testing.T) {
	ctx := t.Context()
	base := t.TempDir()
	downloadDir, library := filepath.Join(base, "downloads"), filepath.Join(base, "library")
	for _, dir := range []string{downloadDir, library} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	const source = "source.mkv"
	const destination = "Movie (2024).mkv"
	if err := os.WriteFile(filepath.Join(downloadDir, source), []byte("synthetic payload"), 0600); err != nil {
		t.Fatal(err)
	}
	roots, err := placement.Open(downloadDir, library)
	if err != nil {
		t.Fatal(err)
	}
	defer roots.Close()
	fingerprint, err := roots.Inspect(ctx, source)
	if err != nil {
		t.Fatal(err)
	}
	const reserve = 128
	free := fingerprint.Size + reserve - 1
	var samples int
	readSpace := func(*os.Root) (*int64, error) {
		samples++
		return &free, nil
	}
	effect := placement.Effect{AttemptID: uuid.New(), ID: "test-space", Source: source, Destination: destination, Fingerprint: fingerprint,
		BeforeCopy: downloads.ImportSpaceCheck(readSpace, fingerprint.Size, reserve), Methods: []placement.Method{placement.MethodCopy}}
	if _, err := roots.Commit(ctx, effect); !errors.Is(err, downloads.ErrMinimumFreeSpace) {
		t.Fatalf("space refusal=%v", err)
	}
	if files, err := os.ReadDir(library); err != nil || len(files) != 0 {
		t.Fatalf("refusal left staged or published files: %v, %v", files, err)
	}
	free++
	if _, err := roots.Commit(ctx, effect); err != nil {
		t.Fatalf("exact capacity was refused: %v", err)
	}
	placed, err := os.Stat(filepath.Join(library, destination))
	if err != nil {
		t.Fatal(err)
	}
	free = 0
	if _, err := roots.Commit(ctx, effect); err != nil {
		t.Fatalf("published replay under low space failed: %v", err)
	}
	replayed, err := os.Stat(filepath.Join(library, destination))
	if err != nil || !os.SameFile(placed, replayed) || samples != 2 {
		t.Fatalf("replay consulted the gate or replaced the file: samples=%d, err=%v", samples, err)
	}
}
