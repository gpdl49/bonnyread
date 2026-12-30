package importing

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/importing/metadatawriter"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatawritersettings"
)

// The jobs that write sidecars for the files of one import (06-import.md
// IMP-074, IMP-075). Each runs after the Record transaction that enqueued it.
const (
	WriteMetadataAction   = "write_metadata"
	TVWriteMetadataAction = "tv_write_metadata"
)

func EnabledMetadataWriters(ctx context.Context, catalog *ent.Client) ([]metadatawriter.MetadataWriter, error) {
	ids, err := catalog.MetadataWriterSettings.Query().Where(metadatawritersettings.Enabled(true)).IDs(ctx)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(metadatawriter.All(), func(writer metadatawriter.MetadataWriter) bool {
		return !slices.Contains(ids, writer.ID())
	}), nil
}

// writeMetadata writes the sidecars of the files an import recorded. It reads
// the writers' settings and the catalog again, so it is safe to repeat.
func WriteMetadata(ctx context.Context, db *store.Store, lock sync.Locker,
	importedFiles func(context.Context) ([]int64, error),
	writeFile func(context.Context, int64, []metadatawriter.MetadataWriter) error,
	complete Completion,
) error {
	lock.Lock()
	defer lock.Unlock()
	writers, err := EnabledMetadataWriters(ctx, db.Catalog)
	if err != nil {
		return err
	}
	if len(writers) != 0 {
		files, err := importedFiles(ctx)
		if err != nil {
			return err
		}
		for _, id := range files {
			if err := writeFile(ctx, id, writers); err != nil {
				return fmt.Errorf("write metadata of file %d: %w", id, err)
			}
		}
	}
	return complete(ctx, func(*store.Tx) error { return nil })
}

// SidecarSubject is what the writers are told about one library file.
type SidecarSubject struct {
	Kind metadatawriter.MediaKind
	// item is the movie or series; files are the episodes, or the movie.
	Item  metadatawriter.Item
	Files []metadatawriter.Item
}

func WriteFileMetadata(ctx context.Context, db *store.Store, stateDir string,
	fileID int64, writers []metadatawriter.MetadataWriter,
	loadSubject func(context.Context, *ent.Client, *ent.CatalogFile) (SidecarSubject, bool, error),
	checkWrite func(context.Context, string) error, suppressWatch func(string, string),
) error {
	catalog := db.Catalog
	file, err := catalog.CatalogFile.Query().Where(catalogfile.IDEQ(fileID), catalogfile.StateEQ(catalogfile.StatePresent)).
		WithRootFolder().WithTitleSlot(func(query *ent.TitleSlotQuery) { query.WithTitle() }).Only(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	root := file.Edges.RootFolder
	if file.Edges.TitleSlot == nil || root.ReadOnly || placement.OverlappingRoots(root.Path, stateDir) {
		return nil
	}
	subject, ok, err := loadSubject(ctx, catalog, file)
	if err != nil || !ok {
		return err
	}
	media := metadatawriter.MediaFile{Path: file.Path}
	var specs []metadatawriter.ExtraSpec
	for _, writer := range writers {
		if !metadatawriter.Serves(writer, subject.Kind) {
			continue
		}
		specs = append(specs, writer.ForItem(ctx, subject.Item, []metadatawriter.MediaFile{media})...)
		specs = append(specs, writer.ForFile(ctx, media, subject.Files)...)
	}
	if len(specs) == 0 {
		return nil
	}
	dir, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := placement.VerifyMarker(dir, root.Marker); err != nil {
		return err
	}
	for _, spec := range specs {
		if err := checkWrite(ctx, filepath.Join(root.Path, filepath.FromSlash(spec.RelPath))); err != nil {
			slog.DebugContext(ctx, "Kept an adopted library path", "root", root.ID, "path", spec.RelPath, "error", err)
			continue
		}
		rows, err := sidecarRows(ctx, catalog, root.ID, spec.RelPath)
		if err != nil {
			return err
		}
		var owned []byte
		for _, row := range rows {
			if row.Managed && row.ContentHash != nil {
				if owned, err = hex.DecodeString(*row.ContentHash); err != nil {
					return err
				}
			}
		}
		suppressWatch(root.ID, spec.RelPath)
		outcome, err := metadatawriter.Write(dir, spec, owned)
		if err != nil {
			return err
		}
		if outcome == metadatawriter.Unmanaged {
			slog.DebugContext(ctx, "Left an unmanaged sidecar unchanged", "root", root.ID, "path", spec.RelPath)
			continue
		}
		if err := recordSidecar(ctx, db, root.ID, file.ID, spec, outcome); err != nil {
			return err
		}
	}
	return nil
}

// sidecarRows returns the rows of a sidecar. A folder sidecar belongs to
// whichever file of the root recorded it first.
func sidecarRows(ctx context.Context, catalog *ent.Client, rootID, rel string) ([]*ent.CatalogFileExtra, error) {
	return catalog.CatalogFileExtra.Query().Where(catalogfileextra.PathEQ(rel),
		catalogfileextra.HasFileWith(catalogfile.RootFolderIDEQ(rootID))).All(ctx)
}

// recordSidecar keeps one managed row, with the content hash, for a sidecar
// the writer put or found in place. A folder sidecar is not recorded again for
// each file beside it.
func recordSidecar(ctx context.Context, db *store.Store, rootID string, fileID int64, spec metadatawriter.ExtraSpec, outcome metadatawriter.Outcome) error {
	hash := hex.EncodeToString(spec.Hash)
	return db.Transact(ctx, func(tx *store.Tx) error {
		// SQLite's write transaction already serializes this lookup.
		if tx.IsPostgres() {
			if _, err := tx.SQL.ExecContext(ctx, "SELECT pg_advisory_xact_lock(hashtext($1))", rootID+"/"+spec.RelPath); err != nil {
				return err
			}
		}
		rows, err := sidecarRows(ctx, tx.Catalog, rootID, spec.RelPath)
		if err != nil {
			return err
		}
		ours := false
		for _, row := range rows {
			if row.ContentHash == nil {
				continue
			}
			ours = true
			if *row.ContentHash != hash {
				if err := row.Update().SetContentHash(hash).Exec(ctx); err != nil {
					return err
				}
				if err := NotifyExtra(ctx, tx, contract.ExtraWritten, "metadata_writer", row, rootID); err != nil {
					return err
				}
			}
		}
		if ours {
			return nil
		}
		// An identical file that someone else recorded stays theirs.
		if outcome == metadatawriter.Unchanged && len(rows) != 0 {
			return nil
		}
		// We created the file, so any other row of it is stale, for example
		// one a concurrent scan added.
		for _, row := range rows {
			if err := tx.Catalog.CatalogFileExtra.DeleteOne(row).Exec(ctx); err != nil {
				return err
			}
		}
		created, err := tx.Catalog.CatalogFileExtra.Create().SetFileID(fileID).SetPath(spec.RelPath).
			SetKind(catalogfileextra.KindNfo).SetManaged(true).SetContentHash(hash).Save(ctx)
		if err != nil {
			return err
		}
		return NotifyExtra(ctx, tx, contract.ExtraWritten, "metadata_writer", created, rootID)
	})
}

// metadataWriterSettings lists every writer; one without a row is disabled.
func ReadMetadataWriterSettings(ctx context.Context, catalog *ent.Client) ([]WriterSetting, error) {
	enabled, err := catalog.MetadataWriterSettings.Query().Where(metadatawritersettings.Enabled(true)).IDs(ctx)
	if err != nil {
		return nil, err
	}
	body := []WriterSetting{}
	for _, id := range metadatawriter.IDsOfWriters() {
		body = append(body, WriterSetting{ID: id, Enabled: slices.Contains(enabled, id)})
	}
	return body, nil
}

func ReplaceMetadataWriterSettings(ctx context.Context, transact identity.AuditTransaction, input []WriterSetting) ([]WriterSetting, error) {
	var body []WriterSetting
	err := transact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		known := metadatawriter.IDsOfWriters()
		enabled := []string{}
		seen := map[string]bool{}
		for i, writer := range input {
			field := fmt.Sprintf("writers[%d]", i)
			if !slices.Contains(known, writer.ID) {
				return problem(http.StatusUnprocessableEntity, "invalid_metadata_writers", field+": unknown metadata writer.")
			}
			if seen[writer.ID] {
				return problem(http.StatusUnprocessableEntity, "invalid_metadata_writers", field+": the writer is listed twice.")
			}
			seen[writer.ID] = true
			if writer.Enabled {
				enabled = append(enabled, writer.ID)
			}
		}
		slices.Sort(enabled)
		if _, err := tx.Catalog.MetadataWriterSettings.Delete().Exec(ctx); err != nil {
			return err
		}
		now := time.Now().UTC()
		for _, id := range known {
			if err := tx.Catalog.MetadataWriterSettings.Create().SetID(id).SetEnabled(slices.Contains(enabled, id)).
				SetUpdatedAt(now).Exec(ctx); err != nil {
				return err
			}
		}
		var err error
		if body, err = ReadMetadataWriterSettings(ctx, tx.Catalog); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "metadata_writers.updated", TargetType: "metadata_writer_settings", TargetID: "global",
			Outcome: auditevent.OutcomeOk, Diff: map[string]any{"enabled": enabled}})
	})
	return body, err
}

type WriterSetting struct {
	ID      string
	Enabled bool
}

func MetadataWritingEnabled(ctx context.Context, tx *store.Tx) (bool, error) {
	return tx.Catalog.MetadataWriterSettings.Query().Where(metadatawritersettings.Enabled(true)).Exist(ctx)
}

// importedFiles returns the catalog files of the job's download or season pack.
func ImportedFiles(ctx context.Context, catalog *ent.Client, target, rootID string,
	packFiles func(context.Context, *ent.Client, string) ([]int64, error),
) ([]int64, error) {
	targets, err := catalog.DownloadTarget.Query().
		Where(downloadtarget.DownloadIDEQ(target), downloadtarget.MediaFileIDNotNil()).All(ctx)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, target := range targets {
		ids = append(ids, *target.MediaFileID)
	}
	if packFiles != nil {
		placed, err := packFiles(ctx, catalog, target)
		if err != nil {
			return nil, err
		}
		ids = append(ids, placed...)
	} else if len(ids) == 0 {
		// A download from before targets were kept names only its path.
		row, err := catalog.Download.Query().Where(download.IDEQ(target)).Only(ctx)
		if ent.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		ids, err = catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(rootID),
			catalogfile.PathEQ(filepath.ToSlash(row.LibraryPath))).IDs(ctx)
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}
