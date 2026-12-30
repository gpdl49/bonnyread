package tv

import (
	"context"
	"path/filepath"
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/importing"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/kinds/tv/importplan"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
)

type packSampleInput struct {
	expected int
	special  bool
}

const packOverrideEvent = "import_override_accepted"

// checkPackSamples uses the single-episode check and its persistent probe cache.
// A shared video must pass for each episode it would place. Reuse even an
// unreadable probe across episodes of the same video in this attempt.
func (work PackImportAttempt) checkPackSamples(ctx context.Context, row *ent.Download, source string, episodes []tvimportplan.EpisodeRef, inputs map[int64]packSampleInput) ([]importpipeline.Code, error) {
	var info libraryscan.MediaInfo
	var probeErr error
	probed := false
	probe := func(ctx context.Context, source string) (libraryscan.MediaInfo, error) {
		if !probed {
			info, probeErr = work.app.ports.ProbeSource(ctx, source)
			probed = true
		}
		return info, probeErr
	}
	var overrides []importpipeline.Code
	for _, episode := range episodes {
		input := inputs[episode.ItemID]
		verdict, err := importing.CheckSample(ctx, work.app.store, probe, row, source, input.special, input.expected)
		if err != nil {
			return nil, err
		}
		if verdict.Detail != "" {
			return nil, packCheckRefusal(verdict.Detail)
		}
		for _, code := range verdict.Overrides {
			if !slices.Contains(overrides, code) {
				overrides = append(overrides, code)
			}
		}
	}
	return overrides, nil
}

func recordPackOverrides(ctx context.Context, tx *store.Tx, id string, overrides []importpipeline.Code) error {
	slices.Sort(overrides)
	for _, code := range slices.Compact(overrides) {
		exists, err := tx.Catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(id),
			downloadevent.TypeEQ(packOverrideEvent), downloadevent.ReasonEQ(string(code))).Exist(ctx)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		if err := tx.Catalog.DownloadEvent.Create().SetDownloadID(id).SetType(packOverrideEvent).SetReason(string(code)).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

type PackEvidence struct{}

func (PackEvidence) VerifyImportedPack(ctx context.Context, catalog *ent.Client, row *ent.Download) error {
	// Season packs journal each placement separately. Check their files
	// again at cleanup, since a file can disappear after import commits.
	pack, err := row.QueryTvPack().Only(ctx)
	if ent.IsNotFound(err) {
		return placement.ErrConflict
	}
	if err != nil {
		return err
	}
	journal, err := ReadPackJournal(ctx, catalog, row.ID)
	if err != nil {
		return err
	}
	if len(journal) == 0 {
		return placement.ErrConflict
	}
	root, err := catalog.RootFolder.Get(ctx, pack.RootFolderID)
	if ent.IsNotFound(err) {
		return placement.ErrConflict
	}
	if err != nil {
		return err
	}
	library, err := placement.OpenLibrary(root.Path)
	if err != nil {
		return err
	}
	defer library.Close()
	if err := placement.VerifyMarker(library, root.Marker); err != nil {
		return err
	}
	for _, op := range journal {
		if !op.Cleaned || op.FileID == nil || op.RootMarker != root.Marker {
			return placement.ErrConflict
		}
		witness, err := importing.PlacementWitness(ctx, catalog, row.ID, packEffectID(op))
		if err != nil {
			return err
		}
		if err := placement.VerifyWitness(ctx, library, filepath.FromSlash(op.LibraryPath), placement.Fingerprint{Size: op.SizeBytes, SHA256: op.Sha256}, &witness.PublishedWitness, false); err != nil {
			return err
		}
	}
	return nil
}
