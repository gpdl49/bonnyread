package store

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/store/ent/extrafile"
	"github.com/gpdl49/bonnyread/internal/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/mediafile"
	"github.com/gpdl49/bonnyread/internal/store/ent/movie"
	"github.com/gpdl49/bonnyread/internal/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/store/ent/titleslot"
)

// MovieSlotDefinitionID names the SlotDefinition that a first-live movie slot
// string maps to. The built-in "1080p" slot becomes "movie-1080p".
func MovieSlotDefinitionID(slot string) string {
	return "movie-" + strings.ToLower(slot)
}

// MovieProjection is where one legacy movie lives in the unified catalog.
// TitleSlotID and ItemSlotID are zero when the movie has no root folder or
// no quality profile yet.
type MovieProjection struct {
	ItemID      int64
	TitleID     int64
	TitleSlotID int64
	ItemSlotID  int64
}

// ProjectMovies projects every legacy movie onto the unified catalog. It runs
// at every start, so it also picks up rows that an N-1 binary wrote during a
// rolling upgrade, and it is idempotent.
func (store *Store) ProjectMovies(ctx context.Context) error {
	ids, err := store.Catalog.Movie.Query().Order(ent.Asc(movie.FieldID)).IDs(ctx)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := store.Transact(ctx, func(tx *Tx) error {
			_, err := ProjectMovie(ctx, tx, id)
			return err
		}); err != nil {
			return fmt.Errorf("project movie %d: %w", id, err)
		}
	}
	return nil
}

// ProjectMovie projects one legacy movie and its downloads onto
// Item(kind=movie), Title, TitleSlot and ItemSlot (D20, RDM-005), and
// recomputes the slot's coverage from its catalog files. Catalog files are
// the movie's file store: a legacy MediaFile row (and its extras) is copied
// once, when it has no catalog_file_id, and never read again. A missing movie
// is not an error.
func ProjectMovie(ctx context.Context, tx *Tx, movieID int) (MovieProjection, error) {
	return projectMovie(ctx, tx, movieID, false, nil)
}

// MovieFilesChanged re-projects a movie after its catalog files changed and
// bumps its ItemSlot version, as DOM-047 requires for incumbent changes.
func MovieFilesChanged(ctx context.Context, tx *Tx, itemID int64) (MovieProjection, error) {
	anchor, err := movieAnchor(ctx, tx.Catalog, itemID)
	if ent.IsNotFound(err) {
		return MovieProjection{}, nil
	}
	if err != nil {
		return MovieProjection{}, err
	}
	return projectMovie(ctx, tx, anchor, true, nil)
}

// ProjectMovieItem re-projects the movie of an item, for example after its
// slot profile changed. A missing movie is not an error.
func ProjectMovieItem(ctx context.Context, tx *Tx, itemID int64) (MovieProjection, error) {
	anchor, err := movieAnchor(ctx, tx.Catalog, itemID)
	if ent.IsNotFound(err) {
		return MovieProjection{}, nil
	}
	if err != nil {
		return MovieProjection{}, err
	}
	return projectMovie(ctx, tx, anchor, false, nil)
}

// movieFileAt is the root and root-relative path of a file being added.
type movieFileAt struct{ root, path string }

// projectMovie projects the movie. next, when set, is a file about to be
// added: it places the TitleSlot of a movie that has no files and no default
// location yet, such as an adopted movie's first file.
func projectMovie(ctx context.Context, tx *Tx, movieID int, filesChanged bool, next *movieFileAt) (MovieProjection, error) {
	var out MovieProjection
	m, err := tx.Catalog.Movie.Get(ctx, movieID)
	if ent.IsNotFound(err) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	legacy, err := tx.Catalog.MediaFile.Query().Where(mediafile.MovieIDEQ(m.ID), mediafile.CatalogFileIDIsNil()).
		Order(ent.Asc(mediafile.FieldID)).All(ctx)
	if err != nil {
		return out, err
	}
	row, err := projectMovieItem(ctx, tx, m)
	if err != nil {
		return out, err
	}
	out.ItemID = row.ID
	owner, err := tx.Catalog.Title.Query().Where(title.ItemIDEQ(row.ID)).Only(ctx)
	if ent.IsNotFound(err) {
		owner, err = tx.Catalog.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).
			SetItemID(row.ID).Save(ctx)
	}
	if err != nil {
		return out, err
	}
	out.TitleID = owner.ID
	slotID, err := ensureMovieSlotDefinition(ctx, tx, m.Slot)
	if err != nil {
		return out, err
	}
	files, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.HasLinksWith(catalogfilelink.HasItemSlotWith(itemslot.ItemIDEQ(row.ID)))).
		Order(ent.Asc(catalogfile.FieldID)).All(ctx)
	if err != nil {
		return out, err
	}
	rootID, folder, err := movieSlotLocation(ctx, tx, m, files, legacy, next)
	if err != nil || rootID == "" {
		return out, err
	}
	profileID, err := movieSlotProfile(ctx, tx, m.Slot)
	if err != nil || profileID == 0 {
		return out, err
	}
	ts, err := tx.Catalog.TitleSlot.Query().Where(titleslot.TitleIDEQ(owner.ID), titleslot.SlotDefinitionIDEQ(slotID)).Only(ctx)
	switch {
	case ent.IsNotFound(err):
		ts, err = tx.Catalog.TitleSlot.Create().SetTitleID(owner.ID).SetSlotDefinitionID(slotID).
			SetRootFolderID(rootID).SetPath(folder).SetQualityProfileID(profileID).Save(ctx)
	case err == nil && m.SlotPath != "" && ts.QualityProfileID != profileID:
		// An adopted placement moves only by a fenced rescan follow-up
		// (IMP-079), never by re-projection.
		ts, err = ts.Update().SetQualityProfileID(profileID).Save(ctx)
	case err == nil && m.SlotPath == "" && (ts.RootFolderID != rootID || ts.Path != folder || ts.QualityProfileID != profileID):
		ts, err = ts.Update().SetRootFolderID(rootID).SetPath(folder).SetQualityProfileID(profileID).Save(ctx)
	}
	if err != nil {
		return out, err
	}
	out.TitleSlotID = ts.ID
	slot, err := tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(row.ID), itemslot.SlotDefinitionIDEQ(slotID)).Only(ctx)
	if err == nil && slot.TitleSlotID != ts.ID {
		// title_slot_id is immutable. Only a hand-edited catalog gets here.
		if err = tx.Catalog.ItemSlot.DeleteOne(slot).Exec(ctx); err == nil {
			err = &ent.NotFoundError{}
		}
	}
	monitored := m.SlotPath == ""
	if ent.IsNotFound(err) {
		slot, err = tx.Catalog.ItemSlot.Create().SetItemID(row.ID).SetTitleSlotID(ts.ID).SetSlotDefinitionID(slotID).
			SetMonitored(monitored).Save(ctx)
	}
	if err != nil {
		return out, err
	}
	out.ItemSlotID = slot.ID
	copied, err := copyLegacyMovieFiles(ctx, tx, ts.ID, slot.ID, legacy)
	if err != nil {
		return out, err
	}
	covered, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.StateEQ(catalogfile.StatePresent),
		catalogfile.HasLinksWith(catalogfilelink.ItemSlotIDEQ(slot.ID))).Exist(ctx)
	if err != nil {
		return out, err
	}
	coverage := itemslot.CoverageNone
	if covered {
		coverage = itemslot.CoverageComplete
	}
	if filesChanged || copied || slot.Monitored != monitored || slot.Coverage != coverage {
		// DOM-047: incumbents and monitoring changes bump the version.
		if err := slot.Update().SetMonitored(monitored).SetCoverage(coverage).AddVersion(1).Exec(ctx); err != nil {
			return out, err
		}
	}
	err = tx.Catalog.Download.Update().Where(download.ItemIDEQ(row.ID),
		download.Or(download.ItemSlotIDIsNil(), download.ItemSlotIDNEQ(slot.ID))).SetItemSlotID(slot.ID).Exec(ctx)
	return out, err
}

func projectMovieItem(ctx context.Context, tx *Tx, m *ent.Movie) (*ent.Item, error) {
	var row *ent.Item
	if m.ItemID != nil {
		found, err := tx.Catalog.Item.Query().Where(item.IDEQ(*m.ItemID), item.KindEQ(item.KindMovie)).Only(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return nil, err
		}
		row = found
	}
	ids := movieExternalIDs(m)
	if row == nil {
		// A movie request may already have created the catalog item (DOM-027).
		// Reuse it unless another legacy movie owns it.
		for _, id := range ids {
			found, err := tx.Catalog.ExternalID.Query().Where(externalid.ProviderEQ(id[0]),
				externalid.NamespaceEQ(id[1]), externalid.ValueEQ(id[2]), externalid.ItemIDNotNil()).Only(ctx)
			if ent.IsNotFound(err) {
				continue
			}
			if err != nil {
				return nil, err
			}
			claimed, err := tx.Catalog.Movie.Query().Where(movie.ItemIDEQ(*found.ItemID), movie.IDNEQ(m.ID)).Exist(ctx)
			if err != nil {
				return nil, err
			}
			if claimed {
				continue
			}
			if row, err = tx.Catalog.Item.Query().Where(item.IDEQ(*found.ItemID), item.KindEQ(item.KindMovie)).Only(ctx); err != nil && !ent.IsNotFound(err) {
				return nil, err
			}
			if row != nil {
				break
			}
		}
	}
	release := time.Date(m.Year, time.January, 1, 0, 0, 0, 0, time.UTC)
	var err error
	if row == nil {
		row, err = tx.Catalog.Item.Create().SetKind(item.KindMovie).SetTitle(m.Title).SetCleanTitle(cleanTVTitle(m.Title)).
			SetReleaseAt(release).SetReleasePrecision(item.ReleasePrecisionYear).SetNillableRuntimeMin(m.RuntimeMinutes).
			SetSortKey(0).SetCatalogState(item.CatalogStateComplete).Save(ctx)
	} else if row.Title != m.Title || row.CleanTitle != cleanTVTitle(m.Title) || row.ReleaseAt == nil || row.ReleaseAt.Year() != m.Year ||
		(m.RuntimeMinutes != nil && (row.RuntimeMin == nil || *row.RuntimeMin != *m.RuntimeMinutes)) {
		update := row.Update().SetTitle(m.Title).SetCleanTitle(cleanTVTitle(m.Title)).SetNillableRuntimeMin(m.RuntimeMinutes)
		if row.ReleaseAt == nil || row.ReleaseAt.Year() != m.Year {
			// The view reads the year from the item (RDM-005).
			update.SetReleaseAt(release).SetReleasePrecision(item.ReleasePrecisionYear)
		}
		row, err = update.Save(ctx)
	}
	if err != nil {
		return nil, err
	}
	if m.ItemID == nil || *m.ItemID != row.ID {
		if err := tx.Catalog.Movie.UpdateOne(m).SetItemID(row.ID).Exec(ctx); err != nil {
			return nil, err
		}
	}
	for _, id := range ids {
		exists, err := tx.Catalog.ExternalID.Query().Where(externalid.ProviderEQ(id[0]), externalid.NamespaceEQ(id[1]),
			externalid.ValueEQ(id[2])).Exist(ctx)
		if err != nil {
			return nil, err
		}
		taken, err := tx.Catalog.ExternalID.Query().Where(externalid.ItemIDEQ(row.ID), externalid.ProviderEQ(id[0]),
			externalid.NamespaceEQ(id[1]), externalid.StateEQ(externalid.StateActive)).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if exists || taken {
			continue
		}
		if err := tx.Catalog.ExternalID.Create().SetItemID(row.ID).SetProvider(id[0]).SetNamespace(id[1]).
			SetValue(id[2]).Exec(ctx); err != nil {
			return nil, err
		}
	}
	return row, nil
}

// movieExternalIDs reads TMDb and IMDb ids from the legacy metadata id and
// aliases as (provider, namespace, value). Adopted rows prefix the metadata
// id with "library:".
func movieExternalIDs(m *ent.Movie) [][3]string {
	var out [][3]string
	seen := map[string]bool{}
	for _, raw := range append([]string{strings.TrimPrefix(m.MetadataID, "library:")}, m.ExternalIds...) {
		provider, value, ok := strings.Cut(raw, ":")
		if !ok || value == "" || seen[raw] {
			continue
		}
		seen[raw] = true
		switch provider {
		case "tmdb":
			out = append(out, [3]string{"tmdb", "movie", value})
		case "imdb":
			out = append(out, [3]string{"imdb", "title", value})
		case "fixture":
			// The metadata fixture service names its movie fixture:<slug>.
			out = append(out, [3]string{"fixture", "movie", value})
		}
	}
	return out
}

func ensureMovieSlotDefinition(ctx context.Context, tx *Tx, slot string) (string, error) {
	id := MovieSlotDefinitionID(slot)
	exists, err := tx.Catalog.SlotDefinition.Query().Where(slotdefinition.IDEQ(id)).Exist(ctx)
	if err != nil || exists {
		return id, err
	}
	// A user may already have a movie slot with this name under another id.
	named, err := tx.Catalog.SlotDefinition.Query().Where(slotdefinition.MediaKindEQ(slotdefinition.MediaKindMovie),
		slotdefinition.NameEQ(slot)).Only(ctx)
	if err == nil {
		return named.ID, nil
	}
	if !ent.IsNotFound(err) {
		return "", err
	}
	return id, tx.Catalog.SlotDefinition.Create().SetID(id).SetName(slot).SetMediaKind(slotdefinition.MediaKindMovie).
		SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("movie").SetDiscriminator(slot).Exec(ctx)
}

// movieSlotLocation returns the root folder and root-relative folder of the
// movie's slot: the folder of its first file. The monitored movie lives in
// the default movie root until it has a file; an adopted movie always has one. An empty root means none is known.
func movieSlotLocation(ctx context.Context, tx *Tx, m *ent.Movie, files []*ent.CatalogFile, legacy []*ent.MediaFile, next *movieFileAt) (string, string, error) {
	var found []movieFileAt
	for _, f := range files {
		found = append(found, movieFileAt{f.RootFolderID, f.Path})
	}
	for _, f := range legacy {
		if f.RootID != "" {
			found = append(found, movieFileAt{f.RootID, f.Path})
		}
	}
	if len(found) == 0 && next != nil && (m.SlotPath != "" || !hasDefaultMovieRoot(ctx, tx)) {
		found = append(found, *next)
	}
	if len(found) > 0 {
		// TitleSlot.path is relative to the root (DOM-043), also for an
		// adopted movie whose legacy slot path is absolute.
		f := found[0]
		folder := path.Dir(f.path)
		if folder == "." {
			folder = strings.TrimSuffix(f.path, path.Ext(f.path))
		}
		return f.root, folder, nil
	}
	if m.SlotPath != "" {
		return "", "", nil
	}
	root, err := tx.Catalog.RootFolder.Query().Where(rootfolder.MediaKindEQ(rootfolder.MediaKindMovie),
		rootfolder.DefaultImportEQ(true)).Only(ctx)
	if ent.IsNotFound(err) {
		return "", "", nil
	}
	if err != nil {
		return "", "", err
	}
	folder := strings.NewReplacer("/", " ", "\\", " ").Replace(fmt.Sprintf("%s (%d)", m.Title, m.Year))
	return root.ID, strings.TrimSpace(folder), nil
}

func hasDefaultMovieRoot(ctx context.Context, tx *Tx) bool {
	ok, err := tx.Catalog.RootFolder.Query().Where(rootfolder.MediaKindEQ(rootfolder.MediaKindMovie),
		rootfolder.DefaultImportEQ(true)).Exist(ctx)
	return err == nil && ok
}

// movieSlotProfile returns the slot's linked quality profile (PRF-084), else
// the oldest movie profile, else zero.
func movieSlotProfile(ctx context.Context, tx *Tx, slot string) (int64, error) {
	link, err := tx.Catalog.SlotProfile.Query().Where(slotprofile.MediaKindEQ(slotprofile.MediaKindMovie),
		slotprofile.SlotEQ(slot)).Only(ctx)
	if err == nil {
		return link.QualityProfileID, nil
	}
	if !ent.IsNotFound(err) {
		return 0, err
	}
	id, err := tx.Catalog.QualityProfile.Query().Where(qualityprofile.MediaKindEQ(qualityprofile.MediaKindMovie)).
		Order(ent.Asc(qualityprofile.FieldID)).FirstID(ctx)
	if ent.IsNotFound(err) {
		return 0, nil
	}
	return id, err
}

// copyLegacyMovieFiles copies legacy MediaFile rows that have no catalog
// file yet, with their extras, into the title slot's catalog files and links
// them to the item slot. It reports whether it copied any.
func copyLegacyMovieFiles(ctx context.Context, tx *Tx, titleSlotID, itemSlotID int64, files []*ent.MediaFile) (bool, error) {
	copied := false
	for _, f := range files {
		if f.RootID == "" {
			continue
		}
		cf, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(f.RootID), catalogfile.PathEQ(f.Path)).Only(ctx)
		switch {
		case ent.IsNotFound(err):
			cf = nil
		case err != nil:
			return false, err
		case cf.TitleSlotID == nil || *cf.TitleSlotID != titleSlotID:
			// Another title owns the path; leave the legacy row uncopied.
			continue
		}
		if cf == nil {
			create := tx.Catalog.CatalogFile.Create().SetRootFolderID(f.RootID).SetPath(f.Path).SetTitleSlotID(titleSlotID).
				SetSizeBytes(f.SizeBytes).SetState(catalogfile.State(f.State.String())).SetMtimeNs(f.MtimeNs).
				SetQuality(f.Quality).SetSource(catalogfile.Source(f.Source.String()))
			if f.State == mediafile.StateMissing {
				since := time.UnixMilli(0).UTC()
				if f.MissingSinceMs != nil {
					since = time.UnixMilli(*f.MissingSinceMs).UTC()
				}
				create.SetMissingSince(since)
			}
			if f.FileKey != "" {
				create.SetFileKey(f.FileKey)
			}
			if f.CandidateID != "" {
				create.SetCandidateID(f.CandidateID)
			}
			if f.Transfer != "" {
				create.SetTransfer(catalogfile.Transfer(f.Transfer.String()))
			}
			if cf, err = create.Save(ctx); err != nil {
				return false, err
			}
			extras, err := tx.Catalog.ExtraFile.Query().Where(extrafile.MediaFileIDEQ(f.ID)).All(ctx)
			if err != nil {
				return false, err
			}
			for _, extra := range extras {
				if err := tx.Catalog.CatalogFileExtra.Create().SetFileID(cf.ID).SetPath(extra.Path).
					SetKind(catalogfileextra.Kind(extra.Kind.String())).SetManaged(extra.Managed).SetLanguage(extra.Language).
					SetForced(extra.Forced).SetHearingImpaired(extra.HearingImpaired).Exec(ctx); err != nil {
					return false, err
				}
			}
		}
		linked, err := tx.Catalog.CatalogFileLink.Query().Where(catalogfilelink.FileIDEQ(cf.ID), catalogfilelink.ItemSlotIDEQ(itemSlotID)).Exist(ctx)
		if err != nil {
			return false, err
		}
		if !linked {
			if err := tx.Catalog.CatalogFileLink.Create().SetFileID(cf.ID).SetItemSlotID(itemSlotID).Exec(ctx); err != nil {
				return false, err
			}
		}
		if err := tx.Catalog.MediaFile.UpdateOne(f).SetCatalogFileID(cf.ID).Exec(ctx); err != nil {
			return false, err
		}
		copied = true
	}
	return copied, nil
}
