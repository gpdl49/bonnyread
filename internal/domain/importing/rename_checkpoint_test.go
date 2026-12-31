//go:build unix

package importing

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

type renameCrashFixture struct {
	State, DSN string
	Plan       ImportOpPlan
	Stop       importop.State
}

func TestRenameCheckpointChild(t *testing.T) {
	config := os.Getenv("BONNYREAD_RENAME_CHECKPOINT_CHILD")
	if config == "" {
		t.Skip("rename subprocess entry point")
	}
	raw, err := os.ReadFile(config)
	if err != nil {
		t.Fatal(err)
	}
	var fixture renameCrashFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	dbConfig, err := store.ParseDatabaseConfig(fixture.DSN)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.WithValue(t.Context(), mutationCheckpointKey{}, func(state importop.State) {
		if state == fixture.Stop {
			if err := syscall.Kill(os.Getpid(), syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			select {}
		}
	})
	db, err := store.OpenConfigured(ctx, fixture.State, dbConfig, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := ExecuteLibraryMutation(ctx, db, "rename:1", fixture.Plan, func(string, string) {}, func(*store.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	t.Fatalf("rename did not stop at %s", fixture.Stop)
}

func TestRenameReplaysEachCheckpoint(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			t.Parallel()
			for _, stop := range []importop.State{importop.StatePlanned, importop.StateStaged, importop.StateTransformed,
				importop.StateRetired, importop.StateCommitted, importop.StateRecorded, importop.StateCleaned, importop.StateDone} {
				t.Run(string(stop), func(t *testing.T) {
					t.Parallel()
					dsn := ""
					if engine == "postgres" {
						dsn = storetest.PostgresDSN(t)
					}
					testRenameCheckpoint(t, dsn, stop, false)
				})
			}
		})
	}
}

func TestCaseOnlyFolderRenameReplaysEachCheckpoint(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("requires atomic no-replace directory rename")
	}
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			for _, stop := range []importop.State{importop.StatePlanned, importop.StateStaged, importop.StateTransformed,
				importop.StateRetired, importop.StateCommitted, importop.StateRecorded, importop.StateCleaned, importop.StateDone} {
				t.Run(string(stop), func(t *testing.T) {
					dsn := ""
					if engine == "postgres" {
						dsn = storetest.PostgresDSN(t)
					}
					testRenameCheckpoint(t, dsn, stop, true)
				})
			}
		})
	}
}

func testRenameCheckpoint(t *testing.T, dsn string, stop importop.State, folder bool) {
	t.Helper()
	ctx := t.Context()
	state := t.TempDir()
	dbConfig, err := store.ParseDatabaseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.OpenConfigured(ctx, state, dbConfig, store.BackupOptions{})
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
	db.Catalog.RootFolder.Create().SetID("root").SetPath(rootPath).SetMarker(marker).SetMediaKind(rootfolder.MediaKindMovie).ExecX(ctx)
	fixture := renameCrashFixture{State: state, DSN: dsn, Stop: stop, Plan: ImportOpPlan{
		RootID: "root", RootPath: rootPath, RootMarker: marker, EffectID: "rename", KeepDir: ".",
	}}
	content := map[string]string{"after.mkv": "library media"}
	pairs := [][2]string{{"before.mkv", "after.mkv"}}
	if folder {
		pairs = [][2]string{{"Harbor/Harbor.mkv", "HARBOR/HARBOR.mkv"}, {"Harbor/poster.jpg", "HARBOR/poster.jpg"}}
		content = map[string]string{"HARBOR/HARBOR.mkv": "library media", "HARBOR/poster.jpg": "artwork"}
		if err := root.Mkdir("Harbor", 0700); err != nil {
			t.Fatal(err)
		}
		fixture.Plan.RenameFolderFrom, fixture.Plan.RenameFolderTo = "Harbor", "HARBOR"
		fixture.Plan.RenameFolderKey, err = placement.RenameFolderKey(root, "Harbor")
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, pair := range pairs {
		if err := root.WriteFile(pair[0], []byte(content[pair[1]]), 0600); err != nil {
			t.Fatal(err)
		}
		witness, err := placement.ReadWitness(root, pair[0])
		if err != nil {
			t.Fatal(err)
		}
		fixture.Plan.Moves = append(fixture.Plan.Moves, LibraryMove{From: pair[0], To: pair[1], Witness: witness,
			Fingerprint: placement.Fingerprint{Size: witness.Size}})
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(config, raw, 0600); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRenameCheckpointChild$")
	cmd.Env = append(os.Environ(), "BONNYREAD_RENAME_CHECKPOINT_CHILD="+config)
	output, err := cmd.CombinedOutput()
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("child at %s: %v (%s)", stop, err, output)
	}
	db, err = store.OpenConfigured(ctx, state, dbConfig, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := db.Catalog.ImportOp.Query().OnlyX(ctx).State; got != stop {
		t.Fatalf("stopped at %s, want %s", got, stop)
	}
	if err := ExecuteLibraryMutation(ctx, db, "rename:1", fixture.Plan, func(string, string) {}, func(*store.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	for name, want := range content {
		if got, err := root.ReadFile(name); err != nil || string(got) != want {
			t.Fatalf("publication %s = %q: %v", name, got, err)
		}
	}
	entries, err := os.ReadDir(rootPath)
	if err != nil || len(entries) != 2 {
		t.Fatalf("library after replay = %v: %v", entries, err)
	}
	if folder {
		files, err := os.ReadDir(filepath.Join(rootPath, "HARBOR"))
		if exact, exactErr := placement.ExactLibraryEntry(root, "Harbor"); exact || exactErr != nil || err != nil || len(files) != 2 {
			t.Fatalf("folder after replay = %v: files error = %v, old spelling exists = %v: %v", files, err, exact, exactErr)
		}
	}
}
