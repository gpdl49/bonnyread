package importing

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/housekeeping"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importop"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

const deletionRecoveryPath = "feature.mkv"

type deletionCrashFixture struct {
	State, DSN string
	FileID     int64
	Stop       importop.State
}

func TestDeletionCheckpointChild(t *testing.T) {
	path := os.Getenv("BONNYREAD_DELETION_CHECKPOINT_CHILD")
	if path == "" {
		t.Skip("deletion subprocess entry point")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var fixture deletionCrashFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	config, err := store.ParseDatabaseConfig(fixture.DSN)
	if err != nil {
		t.Fatal(err)
	}
	db := openDeletionRecoveryDB(t, fixture.State, config)
	defer db.Close()
	ctx := context.WithValue(t.Context(), mutationCheckpointKey{}, func(state importop.State) {
		if state == fixture.Stop {
			os.Exit(42)
		}
	})
	if err := deleteForRecovery(ctx, db, fixture.FileID); err != nil {
		t.Fatal(err)
	}
	t.Fatalf("deletion did not stop at %s", fixture.Stop)
}

func TestDeletionRecoversEachCheckpoint(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			for _, checkpoint := range []struct {
				state    importop.State
				recorded bool
			}{
				{importop.StatePlanned, false}, {importop.StateStaged, false}, {importop.StateTransformed, false},
				{importop.StateRetired, false}, {importop.StateCommitted, false}, {importop.StateRecorded, true},
				{importop.StateCleaned, true}, {importop.StateDone, true},
			} {
				t.Run(string(checkpoint.state), func(t *testing.T) {
					ctx := t.Context()
					var dsn string
					if engine == "postgres" {
						dsn = storetest.PostgresDSN(t)
					}
					config, err := store.ParseDatabaseConfig(dsn)
					if err != nil {
						t.Fatal(err)
					}
					state := t.TempDir()
					db := openDeletionRecoveryDB(t, state, config)
					root, file := seedDeletionRecovery(t, db)
					if err := db.Close(); err != nil {
						t.Fatal(err)
					}
					fixture := deletionCrashFixture{State: state, DSN: dsn, FileID: file.ID, Stop: checkpoint.state}
					path := filepath.Join(t.TempDir(), "checkpoint.json")
					raw, err := json.Marshal(fixture)
					if err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, raw, 0600); err != nil {
						t.Fatal(err)
					}
					cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestDeletionCheckpointChild$")
					cmd.Env = append(os.Environ(), "BONNYREAD_DELETION_CHECKPOINT_CHILD="+path)
					out, err := cmd.CombinedOutput()
					var exited *exec.ExitError
					if !errors.As(err, &exited) || exited.ExitCode() != 42 {
						t.Fatalf("child did not exit at checkpoint: %v\n%s", err, out)
					}
					restarted := openDeletionRecoveryDB(t, state, config)
					defer restarted.Close()
					journal := restarted.Catalog.ImportOp.Query().OnlyX(ctx)
					if journal.State != checkpoint.state {
						t.Fatalf("journal state %s, want %s", journal.State, checkpoint.state)
					}
					if err := RecoverFileDeletions(ctx, restarted, discardDeletionWatch); err != nil {
						t.Fatal(err)
					}
					checkRecoveredDeletion(t, restarted, root, file, checkpoint.recorded)
					if !checkpoint.recorded {
						if err := deleteForRecovery(ctx, restarted, file.ID); err != nil {
							t.Fatalf("retry after recovery: %v", err)
						}
						checkRecoveredDeletion(t, restarted, root, file, true)
					}
				})
			}
		})
	}
}

func TestDeletionRecoveryWaitsForLiveMutation(t *testing.T) {
	t.Run("filesystem lock", func(t *testing.T) {
		checkDeletionRecoveryWaits(t, t.Context(), false)
	})
	t.Run("unsupported filesystem lock", func(t *testing.T) {
		ctx := context.WithValue(t.Context(), deletionSharedLockKey{}, func(context.Context, *os.Root) (func(), error) {
			return nil, placement.ErrMutationLockUnsupported
		})
		checkDeletionRecoveryWaits(t, ctx, true)
	})
}

func checkDeletionRecoveryWaits(t *testing.T, ctx context.Context, checkCancellation bool) {
	t.Helper()
	db := openDeletionRecoveryDB(t, t.TempDir(), store.DatabaseConfig{})
	defer db.Close()
	root, file := seedDeletionRecovery(t, db)
	retired, resume := make(chan struct{}), make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(resume) })
	held := context.WithValue(ctx, mutationCheckpointKey{}, func(state importop.State) {
		if state == importop.StateRetired {
			close(retired)
			<-resume
		}
	})
	liveDone := make(chan error, 1)
	go func() { liveDone <- deleteForRecovery(held, db, file.ID) }()
	select {
	case <-retired:
	case err := <-liveDone:
		t.Fatalf("live deletion did not reach Retired: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("live deletion did not reach Retired")
	}
	// Capture the unrecorded journal before releasing the live operation.
	// Recovery must read that journal again when it obtains the root lock.
	stale := db.Catalog.ImportOp.Query().OnlyX(ctx)
	var plan ImportOpPlan
	if err := json.Unmarshal(stale.Plan, &plan); err != nil {
		t.Fatal(err)
	}
	recover := func(ctx context.Context) error {
		return executeLibraryMutation(ctx, db, stale.Owner, plan, discardDeletionWatch, nil, nil, stale.ID)
	}
	if checkCancellation {
		waitCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
		defer cancel()
		if err := recover(waitCtx); !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("recovery waiting for the process lock returned %v", err)
		}
	}
	recovered := make(chan error, 1)
	go func() { recovered <- recover(ctx) }()
	select {
	case err := <-recovered:
		t.Fatalf("recovery did not wait for the live deletion: %v", err)
	case <-time.After(150 * time.Millisecond):
	}
	release.Do(func() { close(resume) })
	if err := <-liveDone; err != nil {
		t.Fatal(err)
	}
	if err := <-recovered; err != nil {
		t.Fatal(err)
	}
	checkRecoveredDeletion(t, db, root, file, true)
}

func TestDeletionRecoveryFailureDoesNotBlockRecyclePurge(t *testing.T) {
	ctx := t.Context()
	db := openDeletionRecoveryDB(t, t.TempDir(), store.DatabaseConfig{})
	defer db.Close()
	root, _ := seedDeletionRecovery(t, db)
	now := time.Now().UTC()
	bin := t.TempDir()
	if err := os.Mkdir(filepath.Join(bin, root.ID), 0700); err != nil {
		t.Fatal(err)
	}
	purged := filepath.Join(bin, root.ID, "retired.mkv")
	if err := os.WriteFile(purged, []byte("retired bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	protected := filepath.Join(bin, "unavailable", "pending.mkv")
	raw, err := json.Marshal(ImportOpPlan{RootID: "unavailable", RootMarker: uuid.New(),
		Retire: []model.RetiredFile{{BinPath: protected}}})
	if err != nil {
		t.Fatal(err)
	}
	db.Catalog.ImportOp.Create().SetID("unavailable").SetOwner(deleteOwnerPrefix + "99").SetState(importop.StateRecorded).SetPlan(raw).ExecX(ctx)
	evidence, err := json.Marshal(importOpEvidence{FinishedAt: now.AddDate(0, 0, -31)})
	if err != nil {
		t.Fatal(err)
	}
	db.Catalog.ImportOp.Create().SetID("finished").SetOwner("fixture").SetState(importop.StateDone).SetPlan([]byte("{}")).SetEvidence(evidence).ExecX(ctx)
	db.Catalog.RecycleEntry.Create().SetRootFolderID(root.ID).SetRelPath("retired.mkv").SetBin(bin).SetBinPath(purged).
		SetSizeBytes(13).SetContentKey("fixture").SetRetiredAt(now.AddDate(0, 0, -8)).ExecX(ctx)
	db.Catalog.RecycleEntry.Create().SetRootFolderID("unavailable").SetRelPath("pending.mkv").SetBin(bin).SetBinPath(protected).
		SetSizeBytes(13).SetContentKey("fixture").SetRetiredAt(now.AddDate(0, 0, -8)).ExecX(ctx)
	var run func(context.Context) (housekeeping.Result, error)
	register := func(_ string, _ time.Duration, fn func(context.Context) (housekeeping.Result, error)) error {
		run = fn
		return nil
	}
	if err := RegisterRecyclePurge(register, db, func() time.Time { return now }, func(context.Context) error { return nil }, discardDeletionWatch); err != nil {
		t.Fatal(err)
	}
	result, err := run(ctx)
	if err == nil || result.Deleted != 2 || db.Catalog.RecycleEntry.Query().OnlyX(ctx).BinPath != protected ||
		db.Catalog.ImportOp.Query().CountX(ctx) != 1 {
		t.Fatalf("purge result %+v, error %v", result, err)
	}
	if _, err := os.Stat(purged); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("expired file was not purged: %v", err)
	}
}

func openDeletionRecoveryDB(t *testing.T, state string, config store.DatabaseConfig) *store.Store {
	t.Helper()
	db, err := store.OpenConfigured(t.Context(), state, config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return db
}

func seedDeletionRecovery(t *testing.T, db *store.Store) (*ent.RootFolder, *ent.CatalogFile) {
	t.Helper()
	ctx := t.Context()
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir, err := os.OpenRoot(path)
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	marker := uuid.New()
	if err := placement.CreateMarker(dir, marker); err != nil {
		t.Fatal(err)
	}
	if err := dir.WriteFile(deletionRecoveryPath, []byte("feature bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	c := db.Catalog
	root := c.RootFolder.Create().SetID("delete-recover").SetPath(path).SetMarker(marker).SetMediaKind("movie").SaveX(ctx)
	c.SlotDefinition.Create().SetID("delete-recover").SetName("Fixture").SetMediaKind("movie").
		SetQualityFamily("video").SetScoreDomain("movie").SetDiscriminator("fixture").ExecX(ctx)
	profile := c.QualityProfile.Create().SetName("Fixture Movie").SetMediaKind("movie").SetItems([]model.QualityProfileItem{}).SetCutoff("fixture").SaveX(ctx)
	item := c.Item.Create().SetKind("movie").SetTitle("Feature").SetCleanTitle("feature").SetSortKey(0).SaveX(ctx)
	title := c.Title.Create().SetKind("movie").SetMediaKind("movie").SetItemID(item.ID).SaveX(ctx)
	slot := c.TitleSlot.Create().SetTitleID(title.ID).SetRootFolderID(root.ID).SetSlotDefinitionID("delete-recover").
		SetQualityProfileID(profile.ID).SetPath("feature").SaveX(ctx)
	file := c.CatalogFile.Create().SetRootFolderID(root.ID).SetTitleSlotID(slot.ID).SetPath(deletionRecoveryPath).SetSizeBytes(13).SaveX(ctx)
	bin, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	c.RecycleBinSettings.Create().SetID(GlobalRecycleBin).SetPath(bin).ExecX(ctx)
	return root, file
}

func deleteForRecovery(ctx context.Context, db *store.Store, id int64) error {
	return DeleteLibraryFile(ctx, db, id, false, time.Now(), discardDeletionWatch,
		func(context.Context, *ent.Client, *ent.CatalogFile) error { return nil })
}

func discardDeletionWatch(string, string) {}

func checkRecoveredDeletion(t *testing.T, db *store.Store, root *ent.RootFolder, file *ent.CatalogFile, recorded bool) {
	t.Helper()
	ctx := t.Context()
	c := db.Catalog
	data, readErr := os.ReadFile(filepath.Join(root.Path, file.Path))
	_, catalogErr := c.CatalogFile.Get(ctx, file.ID)
	if recorded {
		entry := c.RecycleEntry.Query().OnlyX(ctx)
		binned, err := os.ReadFile(entry.BinPath)
		if !errors.Is(readErr, fs.ErrNotExist) || !ent.IsNotFound(catalogErr) || err != nil || string(binned) != "feature bytes" {
			t.Fatalf("recorded recovery: original %v, catalogue %v, recycled %q, %v", readErr, catalogErr, binned, err)
		}
	} else if readErr != nil || string(data) != "feature bytes" || catalogErr != nil || c.RecycleEntry.Query().ExistX(ctx) {
		t.Fatalf("unrecorded recovery: original %q, %v, catalogue %v", data, readErr, catalogErr)
	}
	journals, err := LibraryMutationOwners(ctx, c, deleteOwnerPrefix+strconv.FormatInt(file.ID, 10))
	if err != nil || len(journals) != 0 {
		t.Fatalf("unfinished deletion journals %v, %v", journals, err)
	}
}
