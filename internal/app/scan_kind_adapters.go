package app

import (
	"context"
	"encoding/json"
	"errors"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/identity"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/quality"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/auditevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// movieScanCatalog loads a movie root's catalogued files and their movies.
func (app *App) movieScanCatalog(ctx context.Context, root *ent.RootFolder, input *libraryscan.Input) error {
	files, err := catalogrow.MovieFiles(ctx, app.store.Catalog, catalogfile.RootFolderIDEQ(root.ID))
	if err != nil {
		return err
	}
	movieIDs := make([]int64, 0, len(files))
	for _, file := range files {
		input.Known = append(input.Known, scanning.KnownFile(file.CatalogFile, file.ItemID))
		movieIDs = append(movieIDs, file.ItemID)
	}
	movies, err := catalogrow.Movies(ctx, app.store.Catalog, item.IDIn(movieIDs...))
	if err != nil {
		return err
	}
	for _, m := range movies {
		input.Movies = append(input.Movies, libraryscan.Movie{ID: m.ID, Title: m.Title, Year: m.Year})
	}
	return nil
}

// tvScanCatalog loads a TV root's catalogued episode files and its series
// placements with their episodes (IMP-079 for TV). A known file's ItemID is
// its TitleSlot.
func (app *App) tvScanCatalog(ctx context.Context, root *ent.RootFolder, input *libraryscan.Input) error {
	input.TV = true
	files, err := libraryrepo.TVFiles(ctx, app.store.Catalog, catalogfile.RootFolderIDEQ(root.ID))
	if err != nil {
		return err
	}
	for _, file := range files {
		known := scanning.KnownFile(file.CatalogFile, file.TitleSlotID)
		known.EpisodeIDs = file.EpisodeIDs
		input.Known = append(input.Known, known)
	}
	placements, err := libraryrepo.TVPlacements(ctx, app.store.Catalog, root.ID)
	if err != nil {
		return err
	}
	for _, placement := range placements {
		series := libraryscan.Series{TitleSlotID: placement.TitleSlot.ID, Folder: placement.TitleSlot.Path, Type: string(placement.SeriesType)}
		for _, episode := range placement.Episodes {
			row := libraryscan.Episode{ItemID: episode.Item.ID, Season: episode.Info.SeasonNumber, Number: episode.Info.EpisodeNumber,
				Absolute: valueOf(episode.Info.AbsoluteNumber), AirDate: valueOf(episode.Info.AirDate), Covered: episode.Covered}
			if episode.ItemSlot != nil {
				row.ItemSlotID = episode.ItemSlot.ID
			}
			series.Episodes = append(series.Episodes, row)
		}
		input.Series = append(input.Series, series)
	}
	return nil
}

// scanEventTypes are the events filtered by root scope (EventVisible).
var scanEventTypes = []string{
	string(gen.ScanCompletedEvent), string(gen.UnmappedFoundEvent), string(gen.FileMovedEvent), string(gen.FileDeletedEvent),
	string(gen.SlotMovedEvent), string(gen.RecyclePurgedEvent),
}

func isScanEvent(kind string) bool { return slices.Contains(scanEventTypes, kind) }

// followSlotPath moves an adopted movie's slot path to the folder its file
// was moved to (IMP-079), so the item keeps pointing at its folder. The
// update is fenced on the slot path the scan saw: a concurrent change wins
// and this one is skipped. The change is audited and published as
// slot.moved. A slot whose old folder still holds another file of the
// movie, or whose new folder is another movie's slot, is left alone.
func followSlotPath(ctx context.Context, tx *store.Tx, audit *identity.AuditSink, root *ent.RootFolder, move libraryscan.Move) error {
	fromFolder, toFolder := path.Dir(move.From), path.Dir(move.To)
	if fromFolder == toFolder {
		return nil
	}
	from := filepath.Join(root.Path, filepath.FromSlash(fromFolder))
	to := filepath.Join(root.Path, filepath.FromSlash(toFolder))
	item, err := catalogrow.MovieByID(ctx, tx.Catalog, move.ItemID)
	if ent.IsNotFound(err) {
		return nil
	}
	if err != nil || item.SlotPath != from {
		return err // first-live movies have no slot path; others moved already
	}
	others, err := catalogrow.MovieFilesOf(ctx, tx.Catalog, item.ID, catalogfile.RootFolderIDEQ(root.ID), catalogfile.IDNEQ(int64(move.ID)))
	if err != nil {
		return err
	}
	if slices.ContainsFunc(others, func(f catalogrow.MovieFile) bool { return path.Dir(f.Path) == fromFolder }) {
		return nil
	}
	// The TitleSlot is the placement of record (DOM-043).
	taken, err := tx.Catalog.TitleSlot.Query().Where(titleslot.RootFolderIDEQ(root.ID), titleslot.PathEQ(toFolder),
		titleslot.IDNEQ(item.TitleSlotID)).Exist(ctx)
	if err != nil || taken {
		return err
	}
	n, err := tx.Catalog.TitleSlot.Update().Where(titleslot.IDEQ(item.TitleSlotID), titleslot.RootFolderIDEQ(root.ID),
		titleslot.PathEQ(fromFolder)).SetPath(toFolder).Save(ctx)
	if err != nil || n == 0 {
		return err
	}
	id, fileID := item.APIID(), strconv.Itoa(move.ID)
	if err := audit.Record(identity.AuditRecord{
		Action: "movie.slot_path_moved", System: "job:library_scan", Outcome: auditevent.OutcomeOk,
		TargetType: "movie", TargetID: id, TargetName: item.Title,
		Diff: map[string]any{"slotPath": map[string]any{"from": from, "to": to}, "rootId": root.ID, "mediaFileId": fileID},
	}); err != nil {
		return err
	}
	return tx.Publish(ctx, "library", string(gen.SlotMovedEvent), gen.LibraryEvent{
		Type: gen.SlotMovedEvent, RootId: root.ID, ItemId: &id, MediaFileId: &fileID, From: &from, To: &to,
	})
}

// fileDeletedNotice returns a function that sends file.deleted (IMP-095)
// for a file about to be removed from the library. Call it after the delete,
// in the same transaction.
func fileDeletedNotice(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, tv bool, owner int64, reason string) (func() error, error) {
	data := map[string]any{
		"file":   map[string]any{"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID, "path": filepath.ToSlash(file.Path), "sizeBytes": file.SizeBytes},
		"reason": reason,
	}
	subject := contract.Subject{Kind: "media_file", ID: strconv.FormatInt(file.ID, 10)}
	if tv {
		links, err := tx.Catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(file.ID)).All(ctx)
		if err != nil {
			return nil, err
		}
		ids := make([]int64, 0, len(links))
		for _, link := range links {
			ids = append(ids, link.ItemSlotID)
		}
		slot, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDIn(ids...)).Order(ent.Asc(itemslot.FieldItemID)).First(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return nil, err
		}
		if slot != nil {
			item := strconv.FormatInt(slot.ItemID, 10)
			data["itemId"], data["slot"] = item, slot.SlotDefinitionID
			subject = contract.Subject{Kind: access.KindTV, ID: item, Slot: slot.SlotDefinitionID}
		}
	} else if owner != 0 {
		item, err := catalogrow.MovieByID(ctx, tx.Catalog, owner)
		if err != nil && !ent.IsNotFound(err) {
			return nil, err
		}
		if item != nil {
			data["itemId"], data["slot"] = item.APIID(), item.Slot
			subject = contract.Subject{Kind: "movie", ID: item.APIID(), Slot: item.Slot}
		}
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return func() error {
		return tx.Publish(ctx, "notifications", contract.FileDeleted, contract.Source{
			Actor: contract.Actor{Type: "system", ID: "library_scan"}, Subject: subject, Data: payload,
		})
	}, nil
}

// notifyScanImport sends file.imported for a file a scan linked in place
// (IMP-079 item 3, IMP-095). It carries no download; fromScan marks it.
func notifyScanImport(ctx context.Context, tx *store.Tx, movieID int64, file *ent.CatalogFile) error {
	item, err := catalogrow.MovieByID(ctx, tx.Catalog, movieID)
	if err != nil {
		return err
	}
	id := item.APIID()
	rel := filepath.ToSlash(file.Path)
	data := map[string]any{
		"targets": []map[string]string{{"itemId": id, "slot": item.Slot}},
		"file":    map[string]any{"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID, "path": rel, "sizeBytes": file.SizeBytes},
		"source":  string(catalogfile.SourceRescan), "sourcePath": rel, "transferMethod": string(catalogfile.TransferInPlace),
		"fromScan": true,
	}
	if file.FileKey != nil {
		data["inode"] = *file.FileKey
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return tx.Publish(ctx, "notifications", contract.FileImported, contract.Source{
		Actor: contract.Actor{Type: "system", ID: "library_scan"}, Subject: contract.Subject{Kind: "movie", ID: id, Slot: item.Slot},
		Data: payload,
	})
}

// R8b and R8c supply the release-name evidence for their file rows.
func scanEvidenceName(ctx context.Context, catalog *ent.Client, root *ent.RootFolder, file *ent.CatalogFile, rel string) (string, error) {
	name := strings.TrimSuffix(path.Base(rel), path.Ext(rel))
	if root.MediaKind == rootfolder.MediaKindTv {
		return importing.TVFileEvidenceName(ctx, catalog, file.ID, rel)
	}
	// The release a download imported into this file names it.
	imported, err := catalog.Download.Query().Where(download.PhaseEQ(download.PhaseImported),
		download.HasTargetsWith(downloadtarget.MediaFileIDEQ(file.ID))).Order(ent.Desc(download.FieldID)).First(ctx)
	if err == nil {
		name = imported.ReleaseTitle
	}
	return name, nil
}

// fileQuality derives a quality id from a release or file name and an
// optional probe: names decide the source and modifier, the probe the
// resolution (IMP-028). It returns "" when neither tells anything.
func fileQuality(engine releaseparser.Engine, kind rootfolder.MediaKind, name, stored string, info *libraryscan.MediaInfo) string {
	if kind == rootfolder.MediaKindTv {
		holder := evaluate.NewIncumbent(engine, "tv", evaluate.File, "", name, time.Time{}, facts.Item{})
		importing.ApplyTVFileQuality(&holder, stored, info)
		if holder.Quality.Quality == quality.Unknown {
			return ""
		}
		return holder.Quality.Quality
	}
	parsed, err := engine.ParseMovie(name)
	attrs := parsed.Attributes
	resolution := attrs.Resolution
	if info != nil {
		if probed := info.Resolution(); probed > 0 {
			resolution = probed
		}
	}
	if err != nil && resolution == 0 {
		return ""
	}
	derived := quality.Derive(attrs.Source, resolution, attrs.Modifier)
	if derived == quality.Unknown {
		return ""
	}
	return derived
}

// R8b supplies this movie link and notice, inside the scan's writer.
func linkScannedMovie(ctx context.Context, tx *store.Tx, rootID string, link libraryscan.Link, key string) (bool, error) {
	file, err := moviecatalog.AddMovieFile(ctx, tx, link.ItemID, moviecatalog.MovieFileInput{RootID: rootID, Path: link.Path,
		SizeBytes: link.Size, MtimeNs: link.MtimeNs, FileKey: key, Source: catalogfile.SourceRescan, Transfer: catalogfile.TransferInPlace})
	if errors.Is(err, moviecatalog.ErrMovieHasNoSlot) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := notifyScanImport(ctx, tx, link.ItemID, file); err != nil {
		return false, err
	}
	return true, nil
}
