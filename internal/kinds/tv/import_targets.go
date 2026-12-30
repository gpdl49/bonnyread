package tv

import (
	"context"
	"path/filepath"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	importing "github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// placeTVTargets plans and places every pending extra target of a TV
// Download whose first file is placed.
func (work *DownloadAttempt) placeTVTargets(ctx context.Context, row *ent.Download, adoption *libraryadoption.Library, reserve int64) ([]importing.TargetPlacement, error) {
	claims := importing.DestinationClaims{}
	claims.Take(*row.RootFolderID, row.LibraryPath)
	catalog := work.search.db.Catalog
	targets, err := importing.ExtraImportTargets(ctx, catalog, row.ID)
	if err != nil {
		return nil, err
	}
	out := make([]importing.TargetPlacement, 0, len(targets))
	payload := placement.Effect{ID: row.ID, Source: filepath.FromSlash(row.SourcePath),
		Fingerprint: placement.Fingerprint{Size: row.SizeBytes, SHA256: row.Sha256}}
	for _, target := range targets {
		if covered, err := importing.SlotCovered(ctx, catalog, target.ItemSlotID); err != nil {
			return nil, err
		} else if covered {
			out = append(out, importing.TargetPlacement{Target: target, Code: importpipeline.AlreadyImported})
			continue
		}
		journaled, err := work.planExtraTarget(ctx, target, func() (string, string, error) {
			journal, err := work.planSlot(ctx, catalog, row, target.ItemSlotID, payload)
			return journal.RootFolderID, journal.LibraryPath, err
		})
		if detail := PlanRefusal(err); detail != "" {
			code, _ := importpipeline.DetailCode(detail)
			out = append(out, importing.TargetPlacement{Target: target, Code: code})
			continue
		}
		if err != nil {
			return nil, err
		}
		p, err := work.placeExtraTarget(ctx, row, journaled, adoption, reserve, claims)
		if err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, nil
}

// recordTVTargets is the Record step of the extra targets, in the first
// target's Record Tx.
func (work *DownloadAttempt) recordTVTargets(ctx context.Context, tx *store.Tx, row, updated *ent.Download, placed []importing.TargetPlacement) error {
	refused := map[int64]importpipeline.Code{}
	for _, p := range placed {
		if p.Code != "" {
			refused[p.Target.ID] = p.Code
			continue
		}
		file, err := tvcatalog.RecordTVTargetImport(ctx, tx, row, p.Target, importing.FileTransfer(p.Transfer))
		if detail := tvImportRefusal(err); detail != "" {
			code, _ := importpipeline.DetailCode(detail)
			refused[p.Target.ID] = code
			continue
		}
		if err != nil {
			return err
		}
		slot, err := tx.Catalog.ItemSlot.Get(ctx, p.Target.ItemSlotID)
		if err != nil {
			return err
		}
		if err := NotifyDownload(ctx, tx, contract.FileImported, updated, slot, work.Job.Args.Requester, file); err != nil {
			return err
		}
	}
	return importing.SettleRefusedTargets(ctx, tx, row.ID, refused)
}

// importing.SettleRefusedTargets records each refused extra target as not_wanted or
// rejected(code), per the reason policy's action for its code (DLD-086
// step 3). Settling frees the slot, so a later grab can fill it.
func (work *DownloadAttempt) planExtraTarget(ctx context.Context, target *ent.DownloadTarget, plan func() (string, string, error)) (*ent.DownloadTarget, error) {
	return importing.PlanExtraTarget(ctx, work.search.db, func(ctx context.Context, tx *store.Tx) error {
		return work.search.db.CheckFence(ctx, tx, work.Fence, work.Job.JobRow)
	}, target, plan)
}

func (work *DownloadAttempt) placeExtraTarget(ctx context.Context, row *ent.Download, target *ent.DownloadTarget, adoption *libraryadoption.Library, reserve int64, claims importing.DestinationClaims) (importing.TargetPlacement, error) {
	return importing.PlaceExtraTarget(ctx, work.search.db.Catalog,
		func(ctx context.Context, root *ent.RootFolder, effect placement.Effect) (placement.Transfer, error) {
			return work.placeImport(ctx, row, root, adoption, effect, nil)
		}, downloads.ImportSpaceCheck(work.ports.AvailableBytes, row.SizeBytes, reserve), row, target, claims)
}
