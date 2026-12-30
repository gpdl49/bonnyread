package importing

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

func TestImportJournalKeepsPolicyAfterRootMove(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	fence := func(context.Context, *store.Tx) error { return nil }
	plan := ImportOpPlan{EffectID: "one", RootID: "root", RootPath: "/before", RootMarker: uuid.New(),
		Source: "source.mkv", Destination: "movie.mkv", Mode: placement.ModeRelease}
	if _, err := openImportOperation(ctx, db, fence, "owner", plan); err != nil {
		t.Fatal(err)
	}
	plan.RootPath, plan.Mode = "/after", placement.ModeRetain
	replayed, err := openImportOperation(ctx, db, fence, "owner", plan)
	if err != nil {
		t.Fatal(err)
	}
	if replayed.plan.Mode != placement.ModeRelease {
		t.Fatalf("saved mode changed to %v", replayed.plan.Mode)
	}
	plan.RootMarker = uuid.New()
	if _, err := openImportOperation(ctx, db, fence, "owner", plan); !errors.Is(err, placement.ErrConflict) {
		t.Fatalf("different root marker: %v", err)
	}
}

func TestImportJournalDoesNotLockRootWhileCopying(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	state, downloads, library := filepath.Join(parent, "state"), filepath.Join(parent, "downloads"), filepath.Join(parent, "library")
	for _, path := range []string{downloads, library} {
		if err := os.Mkdir(path, 0700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(library)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	marker := uuid.New()
	if err := placement.CreateMarker(root, marker); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(ctx, state)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	row := db.Catalog.RootFolder.Create().SetID("root").SetPath(library).SetMarker(marker).SetMediaKind(rootfolder.MediaKindMovie).SaveX(ctx)
	files, err := placement.OpenDownloads(downloads)
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	effects := map[string]placement.Effect{}
	for _, id := range []string{"first", "second"} {
		if err := os.WriteFile(filepath.Join(downloads, id+".mkv"), []byte(id), 0600); err != nil {
			t.Fatal(err)
		}
		fingerprint, err := files.Inspect(ctx, id+".mkv")
		if err != nil {
			t.Fatal(err)
		}
		effects[id] = placement.Effect{ID: id, Source: id + ".mkv", Destination: id + ".mkv",
			Fingerprint: fingerprint, Methods: []placement.Method{placement.MethodCopy}}
	}
	started, resumed := make(chan struct{}), make(chan struct{})
	first := effects["first"]
	first.BeforeCopy = func(*os.Root) error {
		close(started)
		select {
		case <-resumed:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	place := func(effect placement.Effect) error {
		_, err := PlaceImport(ctx, db, state, effect.ID, func(context.Context, *store.Tx) error { return nil },
			row, effect, nil, func(context.Context, string) error { return nil },
			func(context.Context, string) (func(), error) { return func() {}, nil },
			func(string, string) {}, files.Commit)
		return err
	}
	finished := make(chan error, 1)
	go func() { finished <- place(first) }()
	defer func() {
		close(resumed)
		if err := <-finished; err != nil {
			t.Error(err)
		}
	}()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := place(effects["second"]); err != nil {
		t.Fatal(err)
	}
}

func TestPruneFinishedImportOpsPreservesDownloadEvidence(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	now := time.Now()
	db.Catalog.Download.Create().SetID("kept").SetReleaseTitle("Example").SetReleaseID("fixture").SetNzbURL("fixture").ExecX(ctx)
	for _, id := range []string{"kept", "pruned"} {
		db.Catalog.ImportOp.Create().SetID(id).SetOwner(id).SetPlan([]byte("{}")).SetState(importop.StateDone).
			SetEvidence([]byte(`{"FinishedAt":"2020-01-01T00:00:00Z"}`)).ExecX(ctx)
	}
	n, err := PruneFinishedImportOps(ctx, db, now)
	if err != nil || n != 1 || db.Catalog.ImportOp.GetX(ctx, "kept").State != importop.StateDone {
		t.Fatalf("pruned %d: %v", n, err)
	}
}

func TestLibraryMutationCompensatesPermanentFailure(t *testing.T) {
	for _, reason := range []string{"occupied", "catalogue"} {
		t.Run(reason, func(t *testing.T) {
			ctx := t.Context()
			db, err := store.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			rootPath, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			root, err := os.OpenRoot(rootPath)
			if err != nil {
				t.Fatal(err)
			}
			defer root.Close()
			marker := uuid.New()
			if err := placement.CreateMarker(root, marker); err != nil {
				t.Fatal(err)
			}
			db.Catalog.RootFolder.Create().SetID("root").SetPath(rootPath).SetMarker(marker).SetMediaKind(rootfolder.MediaKindMovie).ExecX(ctx)
			if err := root.WriteFile("old.mkv", []byte("library media"), 0600); err != nil {
				t.Fatal(err)
			}
			witness, err := placement.ReadWitness(root, "old.mkv")
			if err != nil {
				t.Fatal(err)
			}
			plan := ImportOpPlan{EffectID: "failed-plan", RootID: "root", RootPath: rootPath, RootMarker: marker, KeepDir: ".",
				Moves: []LibraryMove{{From: "old.mkv", To: "new.mkv", Witness: witness, Fingerprint: placement.Fingerprint{Size: witness.Size}}}}
			suppress := func(_, path string) {
				if reason == "occupied" && path == "new.mkv" {
					if err := root.WriteFile(path, []byte("unrelated file"), 0600); err != nil {
						t.Error(err)
					}
				}
			}
			err = ExecuteLibraryMutation(ctx, db, "rename:1", plan, suppress, func(*store.Tx) error { return ErrMutationRejected })
			if err == nil || db.Catalog.ImportOp.Query().OnlyX(ctx).State != importop.StateFailed {
				t.Fatalf("failed rename was not compensated: %v", err)
			}
			if content, err := root.ReadFile("old.mkv"); err != nil || string(content) != "library media" {
				t.Fatalf("original file = %q: %v", content, err)
			}
			if content, err := root.ReadFile("new.mkv"); reason == "occupied" && (err != nil || string(content) != "unrelated file") ||
				reason == "catalogue" && !os.IsNotExist(err) {
				t.Fatalf("compensation changed the destination: %q: %v", content, err)
			}
			if err := ExecuteLibraryMutation(ctx, db, "rename:1", plan, suppress, func(*store.Tx) error { return nil }); !errors.Is(err, ErrMutationRejected) {
				t.Fatalf("replaying the same failed plan = %v", err)
			}
			plan.EffectID, plan.Moves[0].To = "different-scheme", "other.mkv"
			if err := ExecuteLibraryMutation(ctx, db, "rename:1", plan, suppress, func(*store.Tx) error { return nil }); err != nil {
				t.Fatal(err)
			}
			if content, err := root.ReadFile("other.mkv"); err != nil || string(content) != "library media" {
				t.Fatalf("new plan's publication = %q: %v", content, err)
			}
			entries, err := fs.ReadDir(root.FS(), ".")
			if err != nil {
				t.Fatal(err)
			}
			want := 2 // marker and new publication
			if reason == "occupied" {
				want++
			}
			if len(entries) != want {
				t.Fatalf("unexpected names after compensation: %v", entries)
			}
		})
	}
}

func TestLibraryMutationResumesAfterRootReturns(t *testing.T) {
	ctx := t.Context()
	db, err := store.Open(ctx, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	parent, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	rootPath := filepath.Join(parent, "library")
	if err := os.Mkdir(rootPath, 0700); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		t.Fatal(err)
	}
	marker := uuid.New()
	if err := placement.CreateMarker(root, marker); err != nil {
		t.Fatal(err)
	}
	if err := root.WriteFile("old.mkv", []byte("library media"), 0600); err != nil {
		t.Fatal(err)
	}
	witness, err := placement.ReadWitness(root, "old.mkv")
	if err != nil {
		t.Fatal(err)
	}
	if err := root.Close(); err != nil {
		t.Fatal(err)
	}
	db.Catalog.RootFolder.Create().SetID("root").SetPath(rootPath).SetMarker(marker).SetMediaKind(rootfolder.MediaKindMovie).ExecX(ctx)
	plan := ImportOpPlan{EffectID: "rename", RootID: "root", RootPath: rootPath, RootMarker: marker, KeepDir: ".",
		Moves: []LibraryMove{{From: "old.mkv", To: "new.mkv", Witness: witness, Fingerprint: placement.Fingerprint{Size: witness.Size}}}}
	if _, err := openImportOperation(ctx, db, func(context.Context, *store.Tx) error { return nil }, "rename:1", plan); err != nil {
		t.Fatal(err)
	}
	protected, err := PendingRenamePaths(ctx, db.Catalog, "root")
	if err != nil || !protected["old.mkv"] || !protected["new.mkv"] {
		t.Fatalf("protected paths = %v: %v", protected, err)
	}
	offline := filepath.Join(parent, "offline")
	if err := os.Rename(rootPath, offline); err != nil {
		t.Fatal(err)
	}
	run := func() error {
		return ExecuteLibraryMutation(ctx, db, "rename:1", plan, func(string, string) {}, func(*store.Tx) error { return nil })
	}
	if err := run(); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("unavailable root: %v", err)
	}
	if err := os.Rename(offline, rootPath); err != nil {
		t.Fatal(err)
	}
	if err := run(); err != nil {
		t.Fatal(err)
	}
	if contents, err := os.ReadFile(filepath.Join(rootPath, "new.mkv")); err != nil || string(contents) != "library media" {
		t.Fatalf("recovered rename: %q: %v", contents, err)
	}
}
