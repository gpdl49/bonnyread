package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/oapi-codegen/nullable"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/importing/recycle"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/recyclebinsettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/recycleentry"
)

// globalRecycleBin is the RecycleBinSettings row that applies to roots
// without their own (06-import.md IMP-087).
const globalRecycleBin = "global"

// recyclePurgeBatch bounds one purge pass; the next pass continues.
const recyclePurgeBatch = 500

// recycleBin is the effective recycle bin of one root.
type recycleBin struct {
	path      string // empty: no recycle bin
	retention time.Duration
}

func binFromRow(row *ent.RecycleBinSettings) recycleBin {
	bin := recycleBin{retention: time.Duration(row.RetentionDays) * 24 * time.Hour}
	if row.Path != nil {
		bin.path = *row.Path
	}
	return bin
}

// recycleBins returns the effective bin of every root with its own settings,
// and the global bin for the rest.
func recycleBins(ctx context.Context, catalog *ent.Client) (map[string]recycleBin, recycleBin, error) {
	rows, err := catalog.RecycleBinSettings.Query().All(ctx)
	if err != nil {
		return nil, recycleBin{}, err
	}
	global := recycleBin{retention: recycle.DefaultRetention}
	roots := make(map[string]recycleBin, len(rows))
	for _, row := range rows {
		if row.ID == globalRecycleBin {
			global = binFromRow(row)
		} else {
			roots[row.ID] = binFromRow(row)
		}
	}
	return roots, global, nil
}

func binFor(roots map[string]recycleBin, global recycleBin, rootID string) recycleBin {
	if bin, ok := roots[rootID]; ok {
		return bin
	}
	return global
}

// retireLibraryFile is the journal's Retire step for one file of a retire
// set (IMP-044, IMP-087): it moves the file into the root's recycle bin and
// records the entry in tx. It reports false when the root has no recycle bin,
// in which case the caller renames the file beside itself and deletes it in
// Clean. The caller restores the entry if its import fails (IMP-047).
func retireLibraryFile(ctx context.Context, tx *store.Tx, root *ent.RootFolder, rel string, now time.Time) (*recycle.Entry, error) {
	roots, global, err := recycleBins(ctx, tx.Catalog)
	if err != nil {
		return nil, err
	}
	bin := binFor(roots, global, root.ID)
	if bin.path == "" {
		return nil, nil
	}
	entry, err := recycle.Retire(root.Path, root.ID, filepath.FromSlash(rel), bin.path, now)
	if err != nil {
		return nil, err
	}
	err = tx.Catalog.RecycleEntry.Create().SetRootFolderID(entry.RootID).SetRelPath(filepath.ToSlash(entry.RelPath)).
		SetBin(bin.path).SetBinPath(entry.BinPath).SetSizeBytes(entry.Size).SetContentKey(entry.ContentKey).
		SetRetiredAt(entry.RetiredAt).Exec(ctx)
	if err != nil {
		return nil, errors.Join(err, recycle.Restore(root.Path, entry))
	}
	return &entry, nil
}

// purgeRecycleBins deletes the recycle-bin entries older than their root's
// retention and emits recycle.purged for each (IMP-088). An entry whose file
// cannot be removed stays for the next pass.
func (app *App) purgeRecycleBins(ctx context.Context, now time.Time) (int, error) {
	catalog := app.store.Catalog
	roots, global, err := recycleBins(ctx, catalog)
	if err != nil {
		return 0, err
	}
	// The shortest retention bounds which entries can be due.
	shortest := global.retention
	for _, bin := range roots {
		shortest = min(shortest, bin.retention)
	}
	entries, err := catalog.RecycleEntry.Query().Where(recycleentry.RetiredAtLTE(now.Add(-shortest))).
		Order(ent.Asc(recycleentry.FieldRetiredAt, recycleentry.FieldID)).Limit(recyclePurgeBatch).All(ctx)
	if err != nil {
		return 0, err
	}
	purged := 0
	var errs []error
	for _, row := range entries {
		if row.RetiredAt.Add(binFor(roots, global, row.RootFolderID).retention).After(now) {
			continue
		}
		entry := recycle.Entry{RootID: row.RootFolderID, RelPath: filepath.FromSlash(row.RelPath), BinPath: row.BinPath}
		if err := recycle.Purge(row.Bin, entry); err != nil {
			errs = append(errs, fmt.Errorf("purge recycle entry %d: %w", row.ID, err))
			continue
		}
		err := app.store.Transact(ctx, func(tx *store.Tx) error {
			if err := tx.Catalog.RecycleEntry.DeleteOneID(row.ID).Exec(ctx); err != nil {
				return err
			}
			path, key := row.RelPath, row.ContentKey
			return tx.Publish(ctx, "library", string(gen.RecyclePurgedEvent), gen.LibraryEvent{
				Type: gen.RecyclePurgedEvent, RootId: row.RootFolderID, Path: &path, ContentKey: &key,
			})
		})
		if err != nil {
			errs = append(errs, err)
			continue
		}
		purged++
	}
	return purged, errors.Join(errs...)
}

func (app *App) GetRecycleBinSettings(ctx context.Context) (gen.RecycleBinSettings, error) {
	return recycleBinSettings(ctx, app.store.Catalog)
}

func recycleBinSettings(ctx context.Context, catalog *ent.Client) (gen.RecycleBinSettings, error) {
	rows, err := catalog.RecycleBinSettings.Query().Order(ent.Asc(recyclebinsettings.FieldID)).All(ctx)
	if err != nil {
		return gen.RecycleBinSettings{}, err
	}
	body := gen.RecycleBinSettings{Path: nullable.NewNullNullable[string](), RetentionDays: int(recycle.DefaultRetention / (24 * time.Hour)),
		Roots: []gen.RecycleBinRootSettings{}}
	for _, row := range rows {
		path := nullable.NewNullNullable[string]()
		if row.Path != nil {
			path.Set(*row.Path)
		}
		if row.ID == globalRecycleBin {
			body.Path, body.RetentionDays = path, row.RetentionDays
			continue
		}
		body.Roots = append(body.Roots, gen.RecycleBinRootSettings{RootId: row.ID, Path: path, RetentionDays: row.RetentionDays})
	}
	return body, nil
}

func (app *App) ReplaceRecycleBinSettings(ctx context.Context, input gen.RecycleBinSettings) (gen.RecycleBinSettings, error) {
	app.rootMu.RLock()
	defer app.rootMu.RUnlock()
	var body gen.RecycleBinSettings
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		roots, err := tx.Catalog.RootFolder.Query().All(ctx)
		if err != nil {
			return err
		}
		check := func(field string, value nullable.Nullable[string], days int) (*string, error) {
			if days < 1 || days > 3650 {
				return nil, problem(http.StatusUnprocessableEntity, "invalid_recycle_bin", field+": retention must be 1 to 3650 days.")
			}
			if value.IsNull() || !value.IsSpecified() {
				return nil, nil
			}
			path := value.MustGet()
			if err := app.checkRecycleBinPath(path, roots); err != nil {
				return nil, problem(http.StatusUnprocessableEntity, "invalid_recycle_bin", field+": "+err.Error())
			}
			return &path, nil
		}
		global, err := check("path", input.Path, input.RetentionDays)
		if err != nil {
			return err
		}
		type rootRow struct {
			id   string
			path *string
			days int
		}
		rows := []rootRow{{id: globalRecycleBin, path: global, days: input.RetentionDays}}
		for i, root := range input.Roots {
			field := fmt.Sprintf("roots[%d]", i)
			if !slices.ContainsFunc(roots, func(row *ent.RootFolder) bool { return row.ID == root.RootId }) {
				return problem(http.StatusUnprocessableEntity, "invalid_recycle_bin", field+": unknown root folder.")
			}
			if slices.ContainsFunc(rows, func(row rootRow) bool { return row.id == root.RootId }) {
				return problem(http.StatusUnprocessableEntity, "invalid_recycle_bin", field+": the root folder is listed twice.")
			}
			path, err := check(field, root.Path, root.RetentionDays)
			if err != nil {
				return err
			}
			rows = append(rows, rootRow{id: root.RootId, path: path, days: root.RetentionDays})
		}
		if _, err := tx.Catalog.RecycleBinSettings.Delete().Exec(ctx); err != nil {
			return err
		}
		now := time.Now().UTC()
		for _, row := range rows {
			if err := tx.Catalog.RecycleBinSettings.Create().SetID(row.id).SetNillablePath(row.path).SetRetentionDays(row.days).
				SetUpdatedAt(now).Exec(ctx); err != nil {
				return err
			}
		}
		if body, err = recycleBinSettings(ctx, tx.Catalog); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "recycle_bin.updated", TargetType: "recycle_bin_settings", TargetID: globalRecycleBin,
			Outcome: auditevent.OutcomeOk, Diff: map[string]any{"path": global, "retentionDays": input.RetentionDays, "roots": len(input.Roots)}})
	})
	return body, err
}

// checkRecycleBinPath requires an existing, writable, canonical directory
// outside every root, the state directory and the download directory, so a
// scan never mistakes retired files for library files.
func (app *App) checkRecycleBinPath(path string, roots []*ent.RootFolder) error {
	if !placement.CanonicalLibraryPath(path) {
		return errors.New("the recycle bin must be an absolute, clean path")
	}
	if real, err := filepath.EvalSymlinks(path); err != nil || real != path {
		return errors.New("the recycle bin must be an existing directory named by its canonical path")
	}
	if err := placement.RealDirectoryPath(path); err != nil {
		return errors.New("the recycle bin must not pass through a link or mount point")
	}
	if info, err := os.Stat(path); err != nil || !info.IsDir() {
		return errors.New("the recycle bin must be a directory")
	}
	if err := placement.DirectoryWritable(path); err != nil {
		return errors.New("the recycle bin must be writable")
	}
	others := []string{app.stateDir, app.downloadDir}
	for _, root := range roots {
		others = append(others, root.Path)
	}
	for _, other := range others {
		if other != "" && placement.OverlappingRoots(path, other) {
			return errors.New("the recycle bin overlaps a root folder, the state directory or the download directory")
		}
	}
	return nil
}
