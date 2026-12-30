package importing

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestLibraryMutationRetainsFilesBeforeRecord(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			for _, action := range []string{"rename", "delete"} {
				t.Run(action, func(t *testing.T) {
					t.Parallel()
					var database store.DatabaseConfig
					if engine == "postgres" {
						database = store.PostgreSQL(storetest.PostgresDSN(t))
					}
					testLibraryMutationRecord(t, database, action)
				})
			}
		})
	}
}

func testLibraryMutationRecord(t *testing.T, database store.DatabaseConfig, action string) {
	t.Helper()
	ctx := t.Context()
	state := t.TempDir()
	db, err := store.OpenConfigured(ctx, state, database, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = db.Close() }()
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
	db.Catalog.RootFolder.Create().SetID("test-root").SetPath(rootPath).SetMarker(marker).SetMediaKind(rootfolder.MediaKindMovie).ExecX(ctx)
	const payload = "unique library file"
	if err := root.WriteFile("before.mkv", []byte(payload), 0600); err != nil {
		t.Fatal(err)
	}
	witness, err := placement.ReadWitness(root, "before.mkv")
	if err != nil {
		t.Fatal(err)
	}
	move := LibraryMove{From: "before.mkv", Fingerprint: placement.Fingerprint{Size: witness.Size}, Witness: witness}
	if action == "rename" {
		move.To = "after.mkv"
	}
	plan := ImportOpPlan{RootID: "test-root", RootPath: rootPath, RootMarker: marker, EffectID: action,
		Moves: []LibraryMove{move}, KeepDir: "."}
	interruption := errors.New("Record aborted")
	suppress := func(string, string) {}
	if err := ExecuteLibraryMutation(ctx, db, action, plan, suppress, func(*store.Tx) error { return interruption }); !errors.Is(err, interruption) {
		t.Fatalf("mutation at Record = %v", err)
	}
	op := db.Catalog.ImportOp.Query().OnlyX(ctx)
	if op.State != importop.StateCommitted {
		t.Fatalf("checkpoint = %s", op.State)
	}
	retired := placement.RetiredName(move.From, op.ID)
	if content, err := root.ReadFile(retired); err != nil || string(content) != payload {
		t.Fatalf("retired bytes before Record = %q, %v", content, err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	db, err = store.OpenConfigured(ctx, state, database, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := ExecuteLibraryMutation(ctx, db, action, plan, suppress, func(*store.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := db.Catalog.ImportOp.GetX(ctx, op.ID).State; got != importop.StateDone {
		t.Fatalf("checkpoint after restart = %s", got)
	}
	if _, err := root.Lstat(retired); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("retired file after Clean = %v", err)
	}
	if move.To != "" {
		if content, err := root.ReadFile(move.To); err != nil || string(content) != payload {
			t.Fatalf("renamed bytes after Clean = %q, %v", content, err)
		}
	}
}
