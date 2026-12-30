package libraryscan

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogextrafile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/subtitle"
)

// SubtitleObserver uses the scan prober and cache selected by composition.
type SubtitleObserver struct {
	HasProber func() bool
	ProbeFile func(context.Context, *ent.RootFolder, Entry) (MediaInfo, error)
}

type SubtitleObservation struct {
	video    Entry
	info     *MediaInfo
	sidecars []ExtraAdd
}

func subtitleProbeKey(entry Entry) string {
	return fmt.Sprintf("1:%d:%d:%s", entry.Size, entry.MtimeNs, entry.Key)
}

func (observer SubtitleObserver) observeCatalogSubtitles(ctx context.Context, root *ent.RootFolder, entry Entry, previous *string) SubtitleObservation {
	observation := SubtitleObservation{video: entry}
	if !observer.HasProber() || (previous != nil && *previous == subtitleProbeKey(entry)) {
		return observation
	}
	info, err := observer.ProbeFile(ctx, root, entry)
	if err != nil {
		slog.Warn("Could not probe library subtitles", "root", root.ID, "path", entry.Path, "error", err)
	} else {
		observation.info = &info
	}
	return observation
}

func (observer SubtitleObserver) ObserveImportedSubtitles(ctx context.Context, root *ent.RootFolder, dir *os.Root, video string, size int64) SubtitleObservation {
	entry, present, err := Stat(dir, video)
	if err != nil || !present || entry.Size != size {
		return SubtitleObservation{}
	}
	observation := observer.observeCatalogSubtitles(ctx, root, entry, nil)
	listing, err := Walk(ctx, dir, WalkOptions{Scope: path.Dir(video)})
	if err == nil {
		for _, sidecar := range MatchExtras(listing.Entries) {
			if sidecar.Kind == ExtraSubtitle && sidecar.OwnerPath == video {
				observation.sidecars = append(observation.sidecars, sidecar)
			}
		}
	}
	return observation
}

func ApplyCatalogSubtitles(ctx context.Context, tx *store.Tx, dir *os.Root, file *ent.CatalogFile, observation SubtitleObservation, checkSidecars bool) error {
	if file.Path != observation.video.Path || file.State != catalogfile.StatePresent {
		return nil
	}
	actual, present, err := Stat(dir, file.Path)
	if err != nil || !present || actual != observation.video {
		return nil
	}
	if err := recordObservedSubtitles(ctx, tx, file, observation); err != nil {
		return err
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
		if _, present, err := Stat(dir, sidecar.Path); err == nil && present {
			if err := IndexSubtitleSidecar(ctx, tx, file, sidecar); err != nil {
				return err
			}
		}
	}
	return nil
}

// RecordImportedSubtitles applies the observation collected immediately
// before the import transaction. The import owns the path during Record.
func RecordImportedSubtitles(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, observation SubtitleObservation) error {
	if file.Path != observation.video.Path || file.State != catalogfile.StatePresent {
		return nil
	}
	if err := recordObservedSubtitles(ctx, tx, file, observation); err != nil {
		return err
	}
	for _, sidecar := range observation.sidecars {
		if err := IndexSubtitleSidecar(ctx, tx, file, sidecar); err != nil {
			return err
		}
	}
	return nil
}

func recordObservedSubtitles(ctx context.Context, tx *store.Tx, file *ent.CatalogFile, observation SubtitleObservation) error {
	key := subtitleProbeKey(observation.video)
	if observation.info != nil && (file.SubtitleProbeKey == nil || *file.SubtitleProbeKey != key) {
		if err := ReconcileEmbeddedSubtitles(ctx, tx, file, observation.info, nil); err != nil {
			return err
		}
		if err := file.Update().SetSubtitleProbeKey(key).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

func CatalogScanFiles(ctx context.Context, catalog *ent.Client, root *ent.RootFolder, dir *os.Root, input *Input) ([]*ent.CatalogFile, error) {
	files, err := catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(root.ID)).WithLinks().All(ctx)
	if err != nil {
		return nil, err
	}
	// Movie files are reconciled by the movie scan (RDM-005), so only
	// reserve paths that it does not already know.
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
		if input.Mode == ModeLight {
			entry, present, err := Stat(dir, file.Path)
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

func (observer SubtitleObserver) ObserveScannedSubtitles(ctx context.Context, root *ent.RootFolder, listing Listing, files []*ent.CatalogFile) map[int64]SubtitleObservation {
	if len(files) == 0 {
		return nil
	}
	entries := make(map[string]Entry, len(listing.Entries))
	for _, entry := range listing.Entries {
		if entry.Class == ClassVideo {
			entries[entry.Path] = entry
		}
	}
	sidecars := map[string][]ExtraAdd{}
	for _, extra := range MatchExtras(listing.Entries) {
		if extra.Kind == ExtraSubtitle {
			sidecars[extra.OwnerPath] = append(sidecars[extra.OwnerPath], extra)
		}
	}

	observations := map[int64]SubtitleObservation{}
	for _, file := range files {
		entry, present := entries[file.Path]
		if !present || file.State != catalogfile.StatePresent || file.TitleSlotID == nil || len(file.Edges.Links) == 0 {
			continue
		}
		observation := observer.observeCatalogSubtitles(ctx, root, entry, file.SubtitleProbeKey)
		observation.sidecars = sidecars[file.Path]
		observations[file.ID] = observation
	}
	return observations
}

func ApplyScannedSubtitles(ctx context.Context, tx *store.Tx, rootID string, dir *os.Root, observations map[int64]SubtitleObservation, checkSidecars bool) error {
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
		if err := ApplyCatalogSubtitles(ctx, tx, dir, file, observation, checkSidecars); err != nil {
			return err
		}
	}
	return nil
}
