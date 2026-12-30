package app

import (
	"context"
	"errors"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"github.com/google/uuid"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

// pausedCopy holds a real placement after its checks, with the destination
// directory open and nothing copied yet, until release is closed.
type pausedCopy struct {
	mediaRoots
	paused, release chan struct{}
}

func (roots *pausedCopy) Commit(ctx context.Context, effect placement.Effect) (placement.Transfer, error) {
	check := effect.BeforeCopy
	effect.Methods = []placement.Method{placement.MethodCopy}
	effect.BeforeCopy = func(dir *os.Root) error {
		if err := check(dir); err != nil {
			return err
		}
		close(roots.paused)
		select {
		case <-roots.release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return roots.mediaRoots.Commit(ctx, effect)
}

// pauseTVCopy starts the import of a journaled download and returns once its
// copy is held. resume lets the copy continue and returns the import's result.
func pauseTVCopy(f *tvWorkerFixture) (resume func() error) {
	f.Helper()
	roots := &pausedCopy{mediaRoots: f.app.files, paused: make(chan struct{}), release: make(chan struct{})}
	f.app.files = roots
	work, result := f.start(workflow.TVImportAction), make(chan error, 1)
	go func() { result <- f.work(work) }()
	resume = sync.OnceValue(func() error {
		close(roots.release)
		return <-result
	})
	f.Cleanup(func() { _ = resume() })
	select {
	case <-roots.paused:
	case err := <-result:
		result <- err
		f.Fatalf("the import ended before its copy: %v", err)
	case <-time.After(30 * time.Second):
		f.Fatal("the import did not reach its copy")
	}
	return resume
}

func wantProblem(t *testing.T, what string, err error, status int) {
	t.Helper()
	var failure *httpapi.Problem
	if !errors.As(err, &failure) || failure.Status != status {
		t.Errorf("%s: %v, want status %d", what, err, status)
	}
}

// A TV copy can take many minutes. Movie roots stay usable for all of it, and
// the TV root stays protected from them.
func TestTVCopyLeavesRootFoldersResponsive(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		f, _, row := journaledTVFixture(t, database)
		app, ctx := f.app, t.Context()
		before := app.store.Catalog.RootFolder.GetX(ctx, tv.MonitoringRootID)
		base := filepath.Dir(before.Path)
		movies, archive := filepath.Join(base, "more-movies"), filepath.Join(base, "archive")
		f.must(os.Mkdir(movies, 0700))
		f.must(os.Mkdir(archive, 0700))
		resume := pauseTVCopy(f)

		// Without the fix the create waits for the copy, and the list then
		// waits behind the create.
		var created gen.RootFolderResource
		var listed gen.RootFolders
		returns := func(what string, call func() error) {
			t.Helper()
			done := make(chan error, 1)
			go func() { done <- call() }()
			select {
			case err := <-done:
				if err != nil {
					t.Errorf("%s: %v", what, err)
				}
			case <-time.After(10 * time.Second):
				t.Errorf("%s waits for the TV copy", what)
				t.Cleanup(func() { _ = resume(); <-done })
			}
		}
		returns("creating a movie root", func() (err error) {
			created, err = app.CreateRootFolder(ctx, gen.RootFolderCreateInput{Path: movies, Kind: gen.RootFolderCreateMovie})
			return err
		})
		returns("listing movie roots", func() (err error) {
			listed, err = app.ListRootFolders(ctx)
			return err
		})
		if t.Failed() {
			return
		}
		if len(listed.Roots) != 2 {
			t.Errorf("%d movie roots are listed, want 2", len(listed.Roots))
		}

		// A read-only root also replaces the registry that placement checks.
		readOnly := true
		returns("creating a read-only root", func() error {
			_, err := app.CreateRootFolder(ctx, gen.RootFolderCreateInput{Path: archive, Kind: gen.RootFolderCreateMovie, ReadOnly: &readOnly})
			return err
		})
		returns("moving a movie root", func() error {
			moved := movies + "-moved"
			if err := os.Rename(movies, moved); err != nil {
				return err
			}
			_, err := app.ReplaceRootFolder(ctx, created.Id, httpapi.NamingETag(created.Version), gen.RootFolderUpdateInput{Path: &moved})
			return err
		})

		// The import has already created this directory.
		inside := filepath.Join(before.Path, filepath.Dir(filepath.FromSlash(row.LibraryPath)))
		alias := filepath.Join(base, "television-alias")
		f.must(os.Symlink(before.Path, alias))
		for path, status := range map[string]int{
			before.Path: http.StatusConflict, inside: http.StatusConflict, base: http.StatusConflict, alias: http.StatusUnprocessableEntity,
		} {
			for _, readOnly := range []bool{false, true} {
				_, err := app.CreateRootFolder(ctx, gen.RootFolderCreateInput{Path: path, Kind: gen.RootFolderCreateMovie, ReadOnly: &readOnly})
				wantProblem(t, "creating "+path, err, status)
			}
			_, err := app.ReplaceRootFolder(ctx, created.Id, httpapi.NamingETag(created.Version+1), gen.RootFolderUpdateInput{Path: &path})
			wantProblem(t, "moving a root to "+path, err, status)
		}
		// The TV root itself cannot change while the app runs.
		tag := httpapi.NamingETag(before.Version)
		_, err := app.ReplaceRootFolder(ctx, tv.MonitoringRootID, tag, gen.RootFolderUpdateInput{})
		wantProblem(t, "editing the TV root", err, http.StatusNotFound)
		wantProblem(t, "deleting the TV root", app.DeleteRootFolder(ctx, tv.MonitoringRootID, tag), http.StatusNotFound)
		returns("deleting a movie root", func() error {
			return app.DeleteRootFolder(ctx, created.Id, httpapi.NamingETag(created.Version+1))
		})

		f.want(download.PhaseImporting, "history_settled")
		f.must(resume())
		f.want(download.PhaseImported, "library_file_recorded")
		f.wantSlot(itemslot.CoverageComplete, 1)
		if content, err := os.ReadFile(f.destination(row)); err != nil || string(content) != tvImportContent {
			t.Errorf("placed file = %q, %v", content, err)
		}
		after := app.store.Catalog.RootFolder.GetX(ctx, tv.MonitoringRootID)
		if after.Path != before.Path || after.Marker != before.Marker || after.Version != before.Version || after.ReadOnly {
			t.Errorf("the TV root changed from %v to %v", before, after)
		}
	})
}

func TestTVImportKeepsFileThatAppearsDuringCopy(t *testing.T) {
	const foreign = "synthetic foreign file"
	f, _, row := journaledTVFixture(t, store.DatabaseConfig{})
	resume := pauseTVCopy(f)
	f.must(os.WriteFile(f.destination(row), []byte(foreign), 0600))
	f.must(resume())
	f.want(download.PhaseImportBlocked, "library_path_conflict")
	f.wantSlot(itemslot.CoverageNone, 0)
	if content, err := os.ReadFile(f.destination(row)); err != nil || string(content) != foreign {
		t.Errorf("the foreign file became %q, %v", content, err)
	}
}

// Placement runs without rootMu only because the reserved root cannot change
// at runtime, so a journal for any other root is refused.
func TestTVImportRefusesUnreservedRoot(t *testing.T) {
	f, roots, row := journaledTVFixture(t, store.DatabaseConfig{})
	other := filepath.Join(filepath.Dir(f.library), "other-television")
	f.must(os.Mkdir(other, 0700))
	dir, err := placement.OpenLibrary(other)
	f.must(err)
	defer dir.Close()
	marker := uuid.New()
	f.must(placement.CreateMarker(dir, marker))
	f.app.store.Catalog.RootFolder.Create().SetID("other-tv").SetPath(other).SetMediaKind(rootfolder.MediaKindTv).
		SetMarker(marker).ExecX(t.Context())
	_, err = f.app.store.State.DB.ExecContext(t.Context(), "UPDATE downloads SET root_folder_id = 'other-tv' WHERE id = ?", row.ID)
	f.must(err)
	f.run(workflow.TVImportAction)
	f.want(download.PhaseImportBlocked, tv.PlanRefusal(tv.ErrImportRoot))
	if entries, err := os.ReadDir(other); err != nil || len(entries) != 1 || roots.commits != 0 {
		t.Errorf("the refused root holds %v after %d placements, %v", entries, roots.commits, err)
	}
}
