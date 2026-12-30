package service

import (
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

func TestAutomaticRenamePathIndex(t *testing.T) {
	files := newNamedFiles()
	paths := map[int64]string{
		1: "Show/Season 1/Episode.mkv",
		2: "Show/Season 1/Episode.en.srt",
		3: "Show/Season 2/Épisode.mkv",
		4: "Show/Season 3",
		5: "alias/Specials/Episode.mkv",
		6: "Shared/Artwork.jpg",
		7: "Shared/Artwork.jpg",
		8: "Alias/Season 1/Episode.mkv",
	}
	for id, name := range paths {
		files.set(id, name)
	}
	for _, candidate := range []string{
		"Show", "Show/Season 1", "Show/Season 1/Episode.mkv/Sub", "Show/Season 1/Other.mkv",
		"Show/Season 2/E\u0301pisode.mkv", "Show/Season 3/Other.mkv", "Show/Season 4/Other.mkv",
		"Other/Season 1/Episode.mkv", "Shared/Artwork.jpg", "Shared/Other.jpg",
		"Show/SEASON 1/Other.mkv", "Alias/Season 1/Other.mkv",
	} {
		for except := range paths {
			want := false
			for id, path := range paths {
				want = want || id != except && conflictingNamingPaths(candidate, path)
			}
			if got := files.conflicts(candidate, except); got != want {
				t.Errorf("conflict for %q excluding %d = %t, want %t", candidate, except, got, want)
			}
		}
	}
	files.set(5, "New Series/Specials/Episode.mkv")
	if files.conflicts("Alias/Season 1/Other.mkv", 0) || !files.conflicts("New Series", 0) {
		t.Fatal("index did not release the old spelling and reserve the new path")
	}

	t.Run("directory cache", func(t *testing.T) {
		const old, next = "series/old.mkv", "series/new.mkv"
		tree := fstest.MapFS{old: {}}
		dirs := make(renameDirectories)
		collision := func(name string) bool {
			t.Helper()
			got, err := renameDiskCollision(t.Context(), tree, dirs, RenamePlanEntry{ProposedPath: name})
			if err != nil {
				t.Fatal(err)
			}
			return got
		}
		if !collision(old) || collision(next) {
			t.Fatal("initial destination lookup did not reflect the directory")
		}
		tree[next] = tree[old]
		delete(tree, old)
		dirs.moveFile(old, next)
		if collision(old) || !collision(next) {
			t.Fatal("cache did not reflect the committed rename")
		}
		delete(tree, next)
		dirs.invalidate(next)
		if collision(next) {
			t.Fatal("lookup reused an invalidated directory listing")
		}
	})
}

func BenchmarkAutomaticRenameLargeRoot(b *testing.B) {
	// Measure the job's collision lookup and journal application on SQLite.
	// Fixture creation and the upstream metadata render are outside the timer.
	logger := slog.Default()
	defer slog.SetDefault(logger)
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	for b.Loop() {
		b.StopTimer()
		svc, plan := largeRenameFixture(b)
		b.StartTimer()
		err := svc.applyAutomaticPlan(b.Context(), 1, "rename:auto:1:", plan, nil)
		b.StopTimer()
		if err != nil {
			b.Fatal(err)
		}
		count := svc.store.Catalog.ImportOp.Query().Where(importop.StateEQ(importop.StateDone)).CountX(b.Context())
		if count != len(plan.Entries) {
			b.Fatalf("journal has %d rows, want %d", count, len(plan.Entries))
		}
		if err := svc.store.Close(); err != nil {
			b.Fatal(err)
		}
		b.StartTimer()
	}
}

func largeRenameFixture(b *testing.B) (*Service, RenamePlan) {
	b.Helper()
	ctx := b.Context()
	db, err := store.Open(ctx, b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	rootPath, err := filepath.EvalSymlinks(b.TempDir())
	if err != nil {
		b.Fatal(err)
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		b.Fatal(err)
	}
	defer root.Close()
	marker := uuid.New()
	if err := placement.CreateMarker(root, marker); err != nil {
		b.Fatal(err)
	}
	const rootID = "fixture"
	db.Catalog.RootFolder.Create().SetID(rootID).SetPath(rootPath).SetMarker(marker).SetMediaKind(rootfolder.MediaKindTv).ExecX(ctx)
	const files, episodes, batchSize = 100_000, 500, 250
	var plan RenamePlan
	dirs := make(map[string]bool)
	for i := 0; i < files; i += batchSize {
		creates := make([]*ent.CatalogFileCreate, batchSize)
		for j := range creates {
			n := i + j
			var name string
			if n < episodes {
				name = fmt.Sprintf("series/old-episode-%03d.mkv", n)
			} else {
				name = fmt.Sprintf("other/%03d/file-%06d.mkv", n/1000, n)
			}
			dir := filepath.Dir(name)
			if !dirs[dir] {
				if err := root.MkdirAll(dir, 0700); err != nil {
					b.Fatal(err)
				}
				dirs[dir] = true
			}
			if err := root.WriteFile(name, nil, 0600); err != nil {
				b.Fatal(err)
			}
			creates[j] = db.Catalog.CatalogFile.Create().SetRootFolderID(rootID).SetPath(name).SetSizeBytes(0)
		}
		created, err := db.Catalog.CatalogFile.CreateBulk(creates...).Save(ctx)
		if err != nil {
			b.Fatal(err)
		}
		for j, file := range created {
			if i+j >= episodes {
				break
			}
			plan.Entries = append(plan.Entries, RenamePlanEntry{
				RootId: rootID, Kind: RenamePlanEntryTV, Status: Rename, MediaFileId: int(file.ID),
				CurrentPath: file.Path, ProposedPath: fmt.Sprintf("series/episode-%03d.mkv", i+j),
			})
		}
	}
	return &Service{store: db, suppressWatch: func(string, string) {}}, plan
}
