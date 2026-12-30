package tv

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strconv"
	"time"

	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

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
)

type Scanner struct{}

// ScanCatalog loads a TV root's catalogued episode files and its series
// placements with their episodes (IMP-079 for TV). A known file's ItemID is
// its TitleSlot.
func (Scanner) ScanCatalog(ctx context.Context, catalog *ent.Client, root *ent.RootFolder, input *libraryscan.Input) error {
	input.TV = true
	files, err := libraryrepo.TVFiles(ctx, catalog, catalogfile.RootFolderIDEQ(root.ID))
	if err != nil {
		return err
	}
	for _, file := range files {
		known := scanning.KnownFile(file.CatalogFile, file.TitleSlotID)
		known.EpisodeIDs = file.EpisodeIDs
		input.Known = append(input.Known, known)
	}
	placements, err := libraryrepo.TVPlacements(ctx, catalog, root.ID)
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

func FileDeletedNotice(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, reason string) (func() error, error) {
	data := map[string]any{
		"file":   map[string]any{"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID, "path": filepath.ToSlash(file.Path), "sizeBytes": file.SizeBytes},
		"reason": reason,
	}
	subject := contract.Subject{Kind: "media_file", ID: strconv.FormatInt(file.ID, 10)}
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

func (Scanner) FileQuality(engine releaseparser.Engine, name, stored string, info *libraryscan.MediaInfo) string {
	holder := evaluate.NewIncumbent(engine, "tv", evaluate.File, "", name, time.Time{}, facts.Item{})
	importing.ApplyTVFileQuality(&holder, stored, info)
	if holder.Quality.Quality == quality.Unknown {
		return ""
	}
	return holder.Quality.Quality
}

func (Scanner) ScanEvidenceName(ctx context.Context, catalog *ent.Client, file *ent.CatalogFile, rel string) (string, error) {
	return importing.TVFileEvidenceName(ctx, catalog, file.ID, rel)
}

func (Scanner) DeletedNotice(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, _ int64, reason string) (func() error, error) {
	return FileDeletedNotice(ctx, tx, file, reason)
}
