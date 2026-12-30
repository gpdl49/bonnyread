package app

import (
	"context"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net/http"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing/metadatawriter"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatawritersettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/tvpackplacement"
)

// The jobs that write sidecars for the files of one import (06-import.md
// IMP-074, IMP-075). Each runs after the Record transaction that enqueued it.
const (
	writeMetadataAction   = "write_metadata"
	tvWriteMetadataAction = "tv_write_metadata"
)

// enqueueMetadata schedules the metadata writers in the Record transaction.
// Nothing is scheduled while every writer is disabled.
func (app *App) enqueueMetadata(ctx context.Context, tx *store.Tx, action string, itemID int64, target, owner, rootID string) error {
	enabled, err := tx.Catalog.MetadataWriterSettings.Query().Where(metadatawritersettings.Enabled(true)).Exist(ctx)
	if err != nil || !enabled {
		return err
	}
	_, err = app.enqueue(ctx, tx, workArgs{Action: action, ItemID: itemID, Target: target, Owner: owner, RootID: rootID}, 0)
	return err
}

func enabledMetadataWriters(ctx context.Context, catalog *ent.Client) ([]metadatawriter.MetadataWriter, error) {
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
func (work attempt) writeMetadata(ctx context.Context) error {
	work.app.rootMu.RLock()
	defer work.app.rootMu.RUnlock()
	writers, err := enabledMetadataWriters(ctx, work.app.store.Catalog)
	if err != nil {
		return err
	}
	if len(writers) != 0 {
		files, err := work.importedFiles(ctx)
		if err != nil {
			return err
		}
		for _, id := range files {
			if err := work.app.writeFileMetadata(ctx, id, writers); err != nil {
				return fmt.Errorf("write metadata of file %d: %w", id, err)
			}
		}
	}
	return work.complete(ctx, func(*store.Tx) error { return nil })
}

// importedFiles returns the catalog files of the job's download or season pack.
func (work attempt) importedFiles(ctx context.Context) ([]int64, error) {
	catalog := work.app.store.Catalog
	targets, err := catalog.DownloadTarget.Query().
		Where(downloadtarget.DownloadIDEQ(work.job.Args.Target), downloadtarget.MediaFileIDNotNil()).All(ctx)
	if err != nil {
		return nil, err
	}
	var ids []int64
	for _, target := range targets {
		ids = append(ids, *target.MediaFileID)
	}
	if work.job.Args.Action == tvWriteMetadataAction {
		placements, err := catalog.TVPackPlacement.Query().
			Where(tvpackplacement.DownloadIDEQ(work.job.Args.Target), tvpackplacement.FileIDNotNil()).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, placed := range placements {
			ids = append(ids, *placed.FileID)
		}
	} else if len(ids) == 0 {
		// A download from before targets were kept names only its path.
		row, err := catalog.Download.Query().Where(download.IDEQ(work.job.Args.Target)).Only(ctx)
		if ent.IsNotFound(err) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		ids, err = catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(work.job.Args.RootID),
			catalogfile.PathEQ(filepath.ToSlash(row.LibraryPath))).IDs(ctx)
		if err != nil {
			return nil, err
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// sidecarSubject is what the writers are told about one library file.
type sidecarSubject struct {
	kind metadatawriter.MediaKind
	// item is the movie or series; files are the episodes, or the movie.
	item  metadatawriter.Item
	files []metadatawriter.Item
}

func (app *App) writeFileMetadata(ctx context.Context, fileID int64, writers []metadatawriter.MetadataWriter) error {
	catalog := app.store.Catalog
	file, err := catalog.CatalogFile.Query().Where(catalogfile.IDEQ(fileID), catalogfile.StateEQ(catalogfile.StatePresent)).
		WithRootFolder().WithTitleSlot(func(query *ent.TitleSlotQuery) { query.WithTitle() }).Only(ctx)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil {
		return err
	}
	root := file.Edges.RootFolder
	if file.Edges.TitleSlot == nil || root.ReadOnly || placement.OverlappingRoots(root.Path, app.stateDir) {
		return nil
	}
	subject, ok, err := loadSidecarSubject(ctx, catalog, file)
	if err != nil || !ok {
		return err
	}
	media := metadatawriter.MediaFile{Path: file.Path}
	var specs []metadatawriter.ExtraSpec
	for _, writer := range writers {
		if !metadatawriter.Serves(writer, subject.kind) {
			continue
		}
		specs = append(specs, writer.ForItem(ctx, subject.item, []metadatawriter.MediaFile{media})...)
		specs = append(specs, writer.ForFile(ctx, media, subject.files)...)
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
		if err := app.rootMu.Adoption().CheckWrite(ctx, filepath.Join(root.Path, filepath.FromSlash(spec.RelPath))); err != nil {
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
		app.SuppressWatch(root.ID, spec.RelPath)
		outcome, err := metadatawriter.Write(dir, spec, owned)
		if err != nil {
			return err
		}
		if outcome == metadatawriter.Unmanaged {
			slog.DebugContext(ctx, "Left an unmanaged sidecar unchanged", "root", root.ID, "path", spec.RelPath)
			continue
		}
		if err := app.recordSidecar(ctx, root.ID, file.ID, spec, outcome); err != nil {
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
func (app *App) recordSidecar(ctx context.Context, rootID string, fileID int64, spec metadatawriter.ExtraSpec, outcome metadatawriter.Outcome) error {
	hash := hex.EncodeToString(spec.Hash)
	return app.store.Transact(ctx, func(tx *store.Tx) error {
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
				if err := notifyExtra(ctx, tx, contract.ExtraWritten, "metadata_writer", row, rootID); err != nil {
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
		return notifyExtra(ctx, tx, contract.ExtraWritten, "metadata_writer", created, rootID)
	})
}

// loadSidecarSubject reads the ids, titles and dates of a file's movie or
// episodes. Descriptions, ratings, genres and images are never read.
func loadSidecarSubject(ctx context.Context, catalog *ent.Client, file *ent.CatalogFile) (sidecarSubject, bool, error) {
	var none sidecarSubject
	links, err := catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(file.ID)).
		WithItemSlot(func(query *ent.ItemSlotQuery) {
			query.WithItem(func(query *ent.ItemQuery) { query.WithEpisodeInfo() })
		}).All(ctx)
	if err != nil || len(links) == 0 {
		return none, false, err
	}
	placed := file.Edges.TitleSlot
	items := make([]*ent.Item, len(links))
	for i, link := range links {
		items[i] = link.Edges.ItemSlot.Edges.Item
	}
	switch items[0].Kind {
	case item.KindMovie:
		movie, err := sidecarItem(ctx, catalog, metadatawriter.ItemMovie, items[0])
		if err != nil {
			return none, false, err
		}
		if movie.Folder, err = movieFolder(ctx, catalog, file); err != nil {
			return none, false, err
		}
		return sidecarSubject{kind: metadatawriter.KindMovie, item: movie, files: []metadatawriter.Item{movie}}, true, nil
	case item.KindEpisode:
		entityID := placed.Edges.Title.EntityID
		if entityID == nil {
			return none, false, nil
		}
		row, err := catalog.Entity.Get(ctx, *entityID)
		if err != nil {
			return none, false, err
		}
		ids, err := externalIDs(ctx, catalog, externalid.EntityIDEQ(row.ID))
		if err != nil {
			return none, false, err
		}
		series := metadatawriter.Item{Type: metadatawriter.ItemSeries, Title: row.Title, IDs: ids}
		if row.Year != nil {
			series.Year = *row.Year
		}
		if strings.HasPrefix(file.Path, placed.Path+"/") {
			series.Folder = placed.Path
		}
		var episodes []metadatawriter.Item
		for _, node := range items {
			info := node.Edges.EpisodeInfo
			if node.Kind != item.KindEpisode || info == nil {
				continue
			}
			episode, err := sidecarItem(ctx, catalog, metadatawriter.ItemEpisode, node)
			if err != nil {
				return none, false, err
			}
			episode.Show, episode.Season, episode.Episode = row.Title, info.SeasonNumber, info.EpisodeNumber
			// The air date is the local calendar date; release_at is not.
			episode.Date, episode.Year = "", 0
			if info.AirDate != nil {
				episode.Date = *info.AirDate
			}
			episodes = append(episodes, episode)
		}
		slices.SortFunc(episodes, func(a, b metadatawriter.Item) int {
			return (a.Season-b.Season)*1_000_000 + a.Episode - b.Episode
		})
		return sidecarSubject{kind: metadatawriter.KindTV, item: series, files: episodes}, true, nil
	default:
		return none, false, nil
	}
}

func sidecarItem(ctx context.Context, catalog *ent.Client, kind metadatawriter.ItemType, node *ent.Item) (metadatawriter.Item, error) {
	ids, err := externalIDs(ctx, catalog, externalid.ItemIDEQ(node.ID))
	if err != nil {
		return metadatawriter.Item{}, err
	}
	out := metadatawriter.Item{Type: kind, Title: node.Title, IDs: ids}
	if node.ReleaseAt != nil {
		out.Year = node.ReleaseAt.UTC().Year()
		// A year or month precision has no day to report.
		if node.ReleasePrecision == item.ReleasePrecisionDay || node.ReleasePrecision == item.ReleasePrecisionInstant {
			out.Date = node.ReleaseAt.UTC().Format(time.DateOnly)
		}
	}
	return out, nil
}

func externalIDs(ctx context.Context, catalog *ent.Client, owner predicate.ExternalID) (metadatawriter.IDs, error) {
	var ids metadatawriter.IDs
	rows, err := catalog.ExternalID.Query().Where(externalid.StateEQ(externalid.StateActive), owner).All(ctx)
	for _, row := range rows {
		switch row.Provider {
		case "tmdb":
			ids.TMDB = row.Value
		case "tvdb":
			ids.TVDB = row.Value
		case "imdb":
			ids.IMDB = row.Value
		}
	}
	return ids, err
}

// movieFolder is the file's folder, unless it is the root itself or also holds
// another title's file.
func movieFolder(ctx context.Context, catalog *ent.Client, file *ent.CatalogFile) (string, error) {
	folder := path.Dir(file.Path)
	if folder == "." {
		return "", nil
	}
	shared, err := catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(file.RootFolderID),
		catalogfile.PathHasPrefix(folder+"/"),
		catalogfile.Or(catalogfile.TitleSlotIDIsNil(), catalogfile.TitleSlotIDNEQ(*file.TitleSlotID))).Exist(ctx)
	if err != nil || shared {
		return "", err
	}
	return folder, nil
}

func (app *App) GetMetadataWriterSettings(ctx context.Context) (gen.MetadataWriterSettings, error) {
	return metadataWriterSettings(ctx, app.store.Catalog)
}

// metadataWriterSettings lists every writer; one without a row is disabled.
func metadataWriterSettings(ctx context.Context, catalog *ent.Client) (gen.MetadataWriterSettings, error) {
	enabled, err := catalog.MetadataWriterSettings.Query().Where(metadatawritersettings.Enabled(true)).IDs(ctx)
	if err != nil {
		return gen.MetadataWriterSettings{}, err
	}
	body := gen.MetadataWriterSettings{Writers: []gen.MetadataWriterSetting{}}
	for _, id := range metadatawriter.IDsOfWriters() {
		body.Writers = append(body.Writers, gen.MetadataWriterSetting{Id: id, Enabled: slices.Contains(enabled, id)})
	}
	return body, nil
}

func (app *App) ReplaceMetadataWriterSettings(ctx context.Context, input gen.MetadataWriterSettings) (gen.MetadataWriterSettings, error) {
	var body gen.MetadataWriterSettings
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		known := metadatawriter.IDsOfWriters()
		enabled := []string{}
		seen := map[string]bool{}
		for i, writer := range input.Writers {
			field := fmt.Sprintf("writers[%d]", i)
			if !slices.Contains(known, writer.Id) {
				return problem(http.StatusUnprocessableEntity, "invalid_metadata_writers", field+": unknown metadata writer.")
			}
			if seen[writer.Id] {
				return problem(http.StatusUnprocessableEntity, "invalid_metadata_writers", field+": the writer is listed twice.")
			}
			seen[writer.Id] = true
			if writer.Enabled {
				enabled = append(enabled, writer.Id)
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
		if body, err = metadataWriterSettings(ctx, tx.Catalog); err != nil {
			return err
		}
		return audit.Record(identity.AuditRecord{Action: "metadata_writers.updated", TargetType: "metadata_writer_settings", TargetID: "global",
			Outcome: auditevent.OutcomeOk, Diff: map[string]any{"enabled": enabled}})
	})
	return body, err
}
