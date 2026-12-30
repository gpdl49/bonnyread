package tv

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
)

// linkTVFile records a new TV file a scan auto-accepted for episodes of a
// series (IMP-079 item 3) and sends file.imported. A refusal (the episodes
// gained a file or left the series since the walk) skips the file: the next
// scan lists it as unmapped.
func (Scanner) LinkScannedFile(ctx context.Context, tx *store.Tx, rootID string, link libraryscan.Link, key string) (bool, error) {
	episodes := make([]int64, 0, len(link.Episodes))
	for _, episode := range link.Episodes {
		episodes = append(episodes, episode.ItemID)
	}
	file, err := tvcatalog.RecordTVFileInPlace(ctx, tx, tvcatalog.TVFileInput{RootID: rootID, Path: link.Path, SizeBytes: link.Size,
		MtimeNs: link.MtimeNs, FileKey: key, Source: catalogfile.SourceRescan, Transfer: catalogfile.TransferInPlace,
		TitleSlotID: link.ItemID, EpisodeIDs: episodes})
	switch {
	case errors.Is(err, tvcatalog.ErrTVImportSlotCovered), errors.Is(err, tvcatalog.ErrTVImportTargetInvalid), errors.Is(err, tvcatalog.ErrTVImportPathTaken):
		return false, nil
	case err != nil:
		return false, err
	}
	return true, notifyTVInPlaceImport(ctx, tx, file, catalogfile.SourceRescan, contract.Actor{Type: "system", ID: "library_scan"})
}

// notifyTVInPlaceImport sends file.imported for a TV file recorded in
// place by a scan or a library import (IMP-095). It carries no download.
func notifyTVInPlaceImport(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, source catalogfile.Source, actor contract.Actor) error {
	links, err := tx.Catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(file.ID)).All(ctx)
	if err != nil {
		return err
	}
	ids := make([]int64, 0, len(links))
	for _, link := range links {
		ids = append(ids, link.ItemSlotID)
	}
	slots, err := tx.Catalog.ItemSlot.Query().Where(itemslot.IDIn(ids...)).Order(ent.Asc(itemslot.FieldItemID)).All(ctx)
	if err != nil || len(slots) == 0 {
		return err
	}
	targets := make([]map[string]string, 0, len(slots))
	for _, slot := range slots {
		targets = append(targets, map[string]string{"itemId": strconv.FormatInt(slot.ItemID, 10), "slot": slot.SlotDefinitionID})
	}
	data := map[string]any{
		"targets":        targets,
		"file":           map[string]any{"id": strconv.FormatInt(file.ID, 10), "rootId": file.RootFolderID, "path": file.Path, "sizeBytes": file.SizeBytes},
		"source":         string(source),
		"sourcePath":     file.Path,
		"transferMethod": string(catalogfile.TransferInPlace),
		"fromScan":       source == catalogfile.SourceRescan,
	}
	if file.FileKey != nil {
		data["inode"] = *file.FileKey
	}
	payload, err := json.Marshal(data)
	if err != nil {
		return err
	}
	return tx.Publish(ctx, "notifications", contract.FileImported, contract.Source{
		Actor: actor, Subject: contract.Subject{Kind: access.KindTV, ID: targets[0]["itemId"], Slot: slots[0].SlotDefinitionID},
		Data: payload,
	})
}

// PublishCoverage re-derives the coverage of TV ItemSlots whose files a
// scan changed and publishes each change. Monitoring is never changed
// (IMP-080): a missing episode file makes a monitored episode wanted again.
func (Scanner) PublishCoverage(ctx context.Context, tx *store.Tx, affected map[int64]bool) error {
	ids := make([]int64, 0, len(affected))
	for id := range affected {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	changed, err := tvcatalog.RefreshTVCoverage(ctx, tx, ids...)
	if err != nil {
		return err
	}
	for _, slot := range changed {
		if err := tx.Publish(ctx, "tv", "item_slot.coverage_changed", map[string]any{
			"type": "item_slot.coverage_changed", "item": strconv.FormatInt(slot.ItemID, 10), "slot": slot.SlotDefinitionID,
			"coverage": string(slot.Coverage), "monitored": slot.Monitored, "cause": "scan", "version": slot.Version,
		}); err != nil {
			return err
		}
	}
	return nil
}

// missingTVFiles lists the missing TV episode files in roots with their
// series and episode numbers (DOM-064).
func MissingFiles(ctx context.Context, catalog *ent.Client, roots []string) ([]scanning.MissingFile, error) {
	files, err := libraryrepo.TVFiles(ctx, catalog, catalogfile.RootFolderIDIn(roots...), catalogfile.StateEQ(catalogfile.StateMissing))
	if err != nil || len(files) == 0 {
		return nil, err
	}
	kind := string(rootfolder.MediaKindTv)
	out := make([]scanning.MissingFile, 0, len(files))
	for _, file := range files {
		since := file.MissingSince.UTC()
		row := scanning.MissingFile{Id: strconv.FormatInt(file.ID, 10), RootId: file.RootFolderID, Path: file.Path,
			SizeBytes: file.SizeBytes, MissingSince: since, DeleteAfter: since.Add(libraryscan.DefaultGrace), MediaKind: &kind}
		if len(file.EpisodeIDs) != 0 {
			row.ItemId = strconv.FormatInt(file.EpisodeIDs[0], 10)
		}
		infos, err := catalog.EpisodeInfo.Query().Where(episodeinfo.HasItemWith(item.IDIn(file.EpisodeIDs...))).
			WithSeason(func(q *ent.EntityQuery) { q.WithParent() }).All(ctx)
		if err != nil {
			return nil, err
		}
		if label := episodeLabel(infos); label != "" {
			row.Episodes = &label
		}
		if len(infos) != 0 && infos[0].Edges.Season != nil && infos[0].Edges.Season.Edges.Parent != nil {
			parent := infos[0].Edges.Season.Edges.Parent
			row.Title = parent.Title
			if parent.Year != nil {
				row.Year = *parent.Year
			}
		}
		out = append(out, row)
	}
	return out, nil
}

// episodeLabel renders canonical numbers as S01E02 or S01E02-E03.
func episodeLabel(infos []*ent.EpisodeInfo) string {
	if len(infos) == 0 {
		return ""
	}
	sorted := slices.Clone(infos)
	slices.SortFunc(sorted, func(a, b *ent.EpisodeInfo) int {
		if a.SeasonNumber != b.SeasonNumber {
			return a.SeasonNumber - b.SeasonNumber
		}
		return a.EpisodeNumber - b.EpisodeNumber
	})
	first, last := sorted[0], sorted[len(sorted)-1]
	label := fmt.Sprintf("S%02dE%02d", first.SeasonNumber, first.EpisodeNumber)
	switch {
	case len(sorted) == 1:
	case first.SeasonNumber == last.SeasonNumber:
		label += fmt.Sprintf("-E%02d", last.EpisodeNumber)
	default:
		label += fmt.Sprintf("-S%02dE%02d", last.SeasonNumber, last.EpisodeNumber)
	}
	return label
}
