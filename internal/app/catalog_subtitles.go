package app

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"

	"github.com/gpdl49/bonnyread/internal/libraryscan"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogextrafile"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/store/ent/subtitle"
)

type catalogSubtitleObservation struct {
	video    libraryscan.Entry
	info     *libraryscan.MediaInfo
	sidecars []libraryscan.ExtraAdd
}

func subtitleProbeKey(entry libraryscan.Entry) string {
	return fmt.Sprintf("1:%d:%d:%s", entry.Size, entry.MtimeNs, entry.Key)
}

func (app *App) observeCatalogSubtitles(ctx context.Context, root *ent.RootFolder, entry libraryscan.Entry, previous *string) catalogSubtitleObservation {
	observation := catalogSubtitleObservation{video: entry}
	if app.scans == nil || app.scans.prober == nil || (previous != nil && *previous == subtitleProbeKey(entry)) {
		return observation
	}
	info, err := app.scans.prober.Probe(ctx, filepath.Join(root.Path, filepath.FromSlash(entry.Path)))
	if err != nil {
		slog.Warn("Could not probe library subtitles", "root", root.ID, "path", entry.Path, "error", err)
	} else {
		observation.info = &info
	}
	return observation
}

func (app *App) observeImportedSubtitles(ctx context.Context, root *ent.RootFolder, dir *os.Root, video string, size int64) catalogSubtitleObservation {
	entry, present, err := libraryscan.Stat(dir, video)
	if err != nil || !present || entry.Size != size {
		return catalogSubtitleObservation{}
	}
	observation := app.observeCatalogSubtitles(ctx, root, entry, nil)
	listing, err := libraryscan.Walk(ctx, dir, libraryscan.WalkOptions{Scope: path.Dir(video)})
	if err == nil {
		for _, sidecar := range libraryscan.MatchExtras(listing.Entries) {
			if sidecar.Kind == libraryscan.ExtraSubtitle && sidecar.OwnerPath == video {
				observation.sidecars = append(observation.sidecars, sidecar)
			}
		}
	}
	return observation
}

func applyCatalogSubtitles(ctx context.Context, tx *store.Tx, dir *os.Root, file *ent.CatalogFile, observation catalogSubtitleObservation, checkSidecars bool) error {
	if file.Path != observation.video.Path || file.State != catalogfile.StatePresent {
		return nil
	}
	actual, present, err := libraryscan.Stat(dir, file.Path)
	if err != nil || !present || actual != observation.video {
		return nil
	}
	key := subtitleProbeKey(actual)
	if observation.info != nil && (file.SubtitleProbeKey == nil || *file.SubtitleProbeKey != key) {
		if err := libraryscan.ReconcileEmbeddedSubtitles(ctx, tx, file, observation.info, nil); err != nil {
			return err
		}
		if err := file.Update().SetSubtitleProbeKey(key).Exec(ctx); err != nil {
			return err
		}
	}
	if checkSidecars {
		extras, err := tx.Catalog.CatalogExtraFile.Query().Where(catalogextrafile.HasSubtitleWith(subtitle.MediaFileIDEQ(file.ID))).All(ctx)
		if err != nil {
			return err
		}
		for _, extra := range extras {
			// Keep extras in unreadable directories and ignore entries outside
			// the listing that still exist on disk.
			if _, err := dir.Lstat(extra.Path); os.IsNotExist(err) {
				if err := tx.Catalog.Subtitle.DeleteOneID(extra.SubtitleID).Exec(ctx); err != nil {
					return err
				}
			}
		}
	}
	for _, sidecar := range observation.sidecars {
		if _, present, err := libraryscan.Stat(dir, sidecar.Path); err == nil && present {
			if err := libraryscan.IndexSubtitleSidecar(ctx, tx, file, sidecar); err != nil {
				return err
			}
		}
	}
	return nil
}

func (app *App) catalogScanFiles(ctx context.Context, root *ent.RootFolder, dir *os.Root, input *libraryscan.Input) ([]*ent.CatalogFile, error) {
	files, err := app.store.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(root.ID)).WithLinks().All(ctx)
	if err != nil {
		return nil, err
	}
	// A projected movie file mirrors a legacy MediaFile at the same path
	// (RDM-005). The legacy reconciler still owns it, so only reserve paths
	// that the legacy catalog does not know.
	legacy := make(map[string]bool, len(input.Known))
	for _, known := range input.Known {
		legacy[known.Path] = true
	}
	input.ReservedVideoPaths = make(map[string]bool, len(files))
	for _, file := range files {
		if legacy[file.Path] {
			continue
		}
		input.ReservedVideoPaths[file.Path] = true
		if input.Mode == libraryscan.ModeLight {
			entry, present, err := libraryscan.Stat(dir, file.Path)
			if err != nil {
				return nil, err
			}
			if present {
				input.Listing.Entries = append(input.Listing.Entries, entry)
			}
		}
	}
	return files, nil
}

func (app *App) observeScannedSubtitles(ctx context.Context, root *ent.RootFolder, listing libraryscan.Listing, files []*ent.CatalogFile) map[int64]catalogSubtitleObservation {
	if len(files) == 0 {
		return nil
	}
	entries := make(map[string]libraryscan.Entry, len(listing.Entries))
	for _, entry := range listing.Entries {
		if entry.Class == libraryscan.ClassVideo {
			entries[entry.Path] = entry
		}
	}
	sidecars := map[string][]libraryscan.ExtraAdd{}
	for _, extra := range libraryscan.MatchExtras(listing.Entries) {
		if extra.Kind == libraryscan.ExtraSubtitle {
			sidecars[extra.OwnerPath] = append(sidecars[extra.OwnerPath], extra)
		}
	}

	observations := map[int64]catalogSubtitleObservation{}
	for _, file := range files {
		entry, present := entries[file.Path]
		if !present || file.State != catalogfile.StatePresent || file.TitleSlotID == nil || len(file.Edges.Links) == 0 {
			continue
		}
		observation := app.observeCatalogSubtitles(ctx, root, entry, file.SubtitleProbeKey)
		observation.sidecars = sidecars[file.Path]
		observations[file.ID] = observation
	}
	return observations
}

func applyScannedSubtitles(ctx context.Context, tx *store.Tx, rootID string, dir *os.Root, observations map[int64]catalogSubtitleObservation, checkSidecars bool) error {
	for id, observation := range observations {
		if observation.info == nil && !checkSidecars {
			continue
		}
		file, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.IDEQ(id), catalogfile.RootFolderIDEQ(rootID),
			catalogfile.TitleSlotIDNotNil(), catalogfile.HasLinks()).Only(ctx)
		if ent.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := applyCatalogSubtitles(ctx, tx, dir, file, observation, checkSidecars); err != nil {
			return err
		}
	}
	return nil
}
