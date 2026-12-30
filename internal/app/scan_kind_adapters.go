package app

import (
	"context"
	"encoding/json"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/kinds/movie"

	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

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
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
)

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

// R8d composes the movie and TV deletion notices.
// fileDeletedNotice returns a function that sends file.deleted (IMP-095)
// for a file about to be removed from the library. Call it after the delete,
// in the same transaction.
func fileDeletedNotice(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, tv bool, owner int64, reason string) (func() error, error) {
	if !tv {
		return movie.MovieDeletedNotice(ctx, tx, file, owner, reason)
	}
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

// R8d composes the two kind evidence lookups for scanning.
func scanEvidenceName(ctx context.Context, catalog *ent.Client, root *ent.RootFolder, file *ent.CatalogFile, rel string) (string, error) {
	if root.MediaKind == rootfolder.MediaKindTv {
		return importing.TVFileEvidenceName(ctx, catalog, file.ID, rel)
	}
	return movie.ScanEvidenceName(ctx, catalog, file, rel)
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
	return movie.FileQuality(engine, name, info)
}
