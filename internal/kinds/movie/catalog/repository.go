package catalog

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// ErrMovieExists reports a movie whose TMDb, IMDb or fixture id another movie
// in the library already has: a movie is added once.
var ErrMovieExists = errors.New("the movie already exists in the library")

// MovieProjection is where a movie lives in the catalog.
type MovieProjection struct {
	ItemID      int64
	TitleID     int64
	TitleSlotID int64
	ItemSlotID  int64
}

// MovieInput describes a movie to create in the catalog (RDM-005).
type MovieInput struct {
	Now                 time.Time
	Title               string
	Year                int
	RuntimeMinutes      *int
	MinimumAvailability *titleslot.MinimumAvailability
	// Slot is the first-live slot string, such as "1080p".
	Slot string
	// ExternalIDs are "tmdb:<id>" and "imdb:<id>" values, optionally
	// prefixed "library:"; other providers are ignored.
	ExternalIDs []string
	// Placement is where an adopted movie's files already are. It is nil for
	// the monitored movie, which lives in the default movie root.
	Placement *MoviePlacement
	// RequestedBy is the user who added the movie, if known. The Intent is
	// disk_import for an adopted movie and manual otherwise (DOM-065).
	RequestedBy string
	// IntentRecorded says that the caller records the Intent itself, as a
	// list entry being fulfilled.
	IntentRecorded bool
}

// MoviePlacement is a root folder and a root-relative folder (DOM-043).
type MoviePlacement struct {
	RootID string
	Folder string
}

// CreateMovie writes a movie as Item(kind=movie), its ExternalIDs, Title,
// TitleSlot and ItemSlot (D20, RDM-005). A movie request may already have
// created the item (DOM-027); it is reused unless another movie owns it. A
// monitored movie is placed in the default movie root. ErrMovieExists reports
// that a monitored add names a movie already in the library, and
// ErrMovieHasNoSlot that no movie root folder or quality profile exists.
func CreateMovie(ctx context.Context, tx *store.Tx, in MovieInput) (*catalogrow.Movie, error) {
	monitored := in.Placement == nil
	ids := movieExternalIDs(in.ExternalIDs)
	// Adding a movie twice is refused; adopting another copy from disk
	// beside it is not.
	if monitored {
		if owner, err := movieOwning(ctx, tx, ids); err != nil {
			return nil, err
		} else if owner != 0 {
			return nil, ErrMovieExists
		}
	}
	row, err := reusableMovieItem(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	release := time.Date(in.Year, time.January, 1, 0, 0, 0, 0, time.UTC)
	if row == nil {
		row, err = tx.Catalog.Item.Create().SetKind(item.KindMovie).SetTitle(in.Title).SetCleanTitle(catalogrow.CleanTitle(in.Title)).
			SetReleaseAt(release).SetReleasePrecision(item.ReleasePrecisionYear).SetNillableRuntimeMin(in.RuntimeMinutes).
			SetSortKey(0).SetCatalogState(item.CatalogStateComplete).Save(ctx)
	} else {
		if row.CatalogState == item.CatalogStateTombstoned {
			if err := tx.BeforeAvailabilityChange(ctx, store.AvailabilityImpact{ItemIDs: []int64{row.ID}}); err != nil {
				return nil, err
			}
		}
		row, err = row.Update().SetTitle(in.Title).SetCleanTitle(catalogrow.CleanTitle(in.Title)).SetReleaseAt(release).
			SetReleasePrecision(item.ReleasePrecisionYear).SetNillableRuntimeMin(in.RuntimeMinutes).
			SetCatalogState(item.CatalogStateComplete).Save(ctx)
	}
	if err != nil {
		return nil, err
	}
	if err := addMovieExternalIDs(ctx, tx, row.ID, ids); err != nil {
		return nil, err
	}
	owner, err := tx.Catalog.Title.Query().Where(title.ItemIDEQ(row.ID)).Only(ctx)
	if ent.IsNotFound(err) {
		owner, err = tx.Catalog.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).
			SetItemID(row.ID).Save(ctx)
	}
	if err != nil {
		return nil, err
	}
	slotID, err := ensureMovieSlotDefinition(ctx, tx, in.Slot)
	if err != nil {
		return nil, err
	}
	placement := in.Placement
	if placement == nil {
		if placement, err = defaultMoviePlacement(ctx, tx, in.Title, in.Year); err != nil {
			return nil, err
		}
	}
	profileID, err := movieSlotProfile(ctx, tx, in.Slot)
	if err != nil {
		return nil, err
	}
	if placement == nil || profileID == 0 {
		return nil, ErrMovieHasNoSlot
	}
	ts, err := tx.Catalog.TitleSlot.Create().SetTitleID(owner.ID).SetSlotDefinitionID(slotID).
		SetRootFolderID(placement.RootID).SetPath(placement.Folder).SetQualityProfileID(profileID).
		SetNillableMinimumAvailability(in.MinimumAvailability).Save(ctx)
	if err != nil {
		return nil, err
	}
	if err := tx.Catalog.ItemSlot.Create().SetItemID(row.ID).SetTitleSlotID(ts.ID).SetSlotDefinitionID(slotID).
		SetMonitored(monitored).Exec(ctx); err != nil {
		return nil, err
	}
	now := in.Now
	if now.IsZero() {
		now = time.Now()
	}
	if err := metadatarepo.TrackMovieRefresh(ctx, tx, row.ID, now); err != nil {
		return nil, err
	}
	if !in.IntentRecorded {
		origin := model.OriginManual
		if !monitored {
			origin = model.OriginDiskImport
		}
		if _, err := catalogrow.EnsureTitleIntent(ctx, tx.Catalog, owner, origin, slotID, in.RequestedBy); err != nil {
			return nil, err
		}
	}
	return catalogrow.MovieByID(ctx, tx.Catalog, row.ID)
}

// SetMovieRuntime records the movie's runtime.
func SetMovieRuntime(ctx context.Context, tx *store.Tx, itemID int64, minutes int) error {
	return tx.Catalog.Item.UpdateOneID(itemID).SetRuntimeMin(minutes).Exec(ctx)
}

// MovieFilesChanged refreshes a movie after its catalog files changed and
// bumps its ItemSlot version, as DOM-047 requires for incumbent changes.
func MovieFilesChanged(ctx context.Context, tx *store.Tx, itemID int64) (MovieProjection, error) {
	return refreshMovie(ctx, tx, itemID, true)
}

// RefreshMovie re-derives a movie's TitleSlot profile, the monitored
// movie's folder, and its coverage, for example after its slot profile
// changed. A missing movie is not an error.
func RefreshMovie(ctx context.Context, tx *store.Tx, itemID int64) (MovieProjection, error) {
	return refreshMovie(ctx, tx, itemID, false)
}

func refreshMovie(ctx context.Context, tx *store.Tx, itemID int64, filesChanged bool) (MovieProjection, error) {
	out := MovieProjection{ItemID: itemID}
	m, err := catalogrow.MovieByID(ctx, tx.Catalog, itemID)
	if ent.IsNotFound(err) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	slot, err := tx.Catalog.ItemSlot.Get(ctx, m.ItemSlotID)
	if err != nil {
		return out, err
	}
	ts, err := tx.Catalog.TitleSlot.Get(ctx, slot.TitleSlotID)
	if err != nil {
		return out, err
	}
	out.TitleID, out.TitleSlotID, out.ItemSlotID = ts.TitleID, ts.ID, slot.ID
	profileID, err := movieSlotProfile(ctx, tx, m.Slot)
	if err != nil {
		return out, err
	}
	update, changed := ts.Update(), false
	if profileID != 0 && ts.QualityProfileID != profileID {
		update.SetQualityProfileID(profileID)
		changed = true
	}
	if slot.Monitored {
		// The monitored movie lives in the folder of its first file, else in
		// the default movie root. An adopted placement moves only by a
		// fenced rescan follow-up (IMP-079).
		at, err := monitoredMoviePlacement(ctx, tx, m, slot.ID)
		if err != nil {
			return out, err
		}
		if at != nil && (ts.RootFolderID != at.RootID || ts.Path != at.Folder) {
			update.SetRootFolderID(at.RootID).SetPath(at.Folder)
			changed = true
		}
	}
	if changed {
		if err := update.Exec(ctx); err != nil {
			return out, err
		}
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
	if slot.Coverage != coverage {
		if err := tx.BeforeAvailabilityChange(ctx, store.AvailabilityImpact{Slot: slot.SlotDefinitionID, ItemIDs: []int64{itemID}}); err != nil {
			return out, err
		}
	}
	if filesChanged || slot.Coverage != coverage {
		// DOM-047: incumbent changes bump the version.
		if err := slot.Update().SetCoverage(coverage).AddVersion(1).Exec(ctx); err != nil {
			return out, err
		}
	}
	return out, nil
}

// movieOwning returns the item of a movie in the library (one with a movie
// ItemSlot) that has one of the ids, or zero.
func movieOwning(ctx context.Context, tx *store.Tx, ids [][3]string) (int64, error) {
	for _, id := range ids {
		found, err := tx.Catalog.ExternalID.Query().Where(catalogrow.ExternalIdentity(id[0], id[1], id[2]), externalid.ItemIDNotNil()).All(ctx)
		if err != nil {
			return 0, err
		}
		for _, row := range found {
			owned, err := tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(*row.ItemID), catalogrow.MovieItemSlot()).Exist(ctx)
			if err != nil {
				return 0, err
			}
			if owned {
				return *row.ItemID, nil
			}
		}
	}
	return 0, nil
}

// reusableMovieItem returns the movie item that a movie request created for
// one of the ids and that no movie owns yet, or nil.
func reusableMovieItem(ctx context.Context, tx *store.Tx, ids [][3]string) (*ent.Item, error) {
	for _, id := range ids {
		found, err := tx.Catalog.ExternalID.Query().Where(catalogrow.ExternalIdentity(id[0], id[1], id[2]), externalid.ItemIDNotNil()).Only(ctx)
		if ent.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		owned, err := tx.Catalog.ItemSlot.Query().Where(itemslot.ItemIDEQ(*found.ItemID), catalogrow.MovieItemSlot()).Exist(ctx)
		if err != nil {
			return nil, err
		}
		if owned {
			continue
		}
		row, err := tx.Catalog.Item.Query().Where(item.IDEQ(*found.ItemID), item.KindEQ(item.KindMovie)).Only(ctx)
		if ent.IsNotFound(err) {
			continue
		}
		return row, err
	}
	return nil, nil
}

func addMovieExternalIDs(ctx context.Context, tx *store.Tx, itemID int64, ids [][3]string) error {
	for _, id := range ids {
		exists, err := tx.Catalog.ExternalID.Query().Where(catalogrow.ExternalIdentity(id[0], id[1], id[2])).Exist(ctx)
		if err != nil {
			return err
		}
		taken, err := tx.Catalog.ExternalID.Query().Where(externalid.ItemIDEQ(itemID), externalid.ProviderEQ(id[0]),
			externalid.NamespaceEQ(id[1]), externalid.StateEQ(externalid.StateActive)).Exist(ctx)
		if err != nil {
			return err
		}
		if exists || taken {
			continue
		}
		if err := tx.Catalog.ExternalID.Create().SetItemID(itemID).SetProvider(id[0]).SetNamespace(id[1]).
			SetValue(id[2]).Exec(ctx); err != nil {
			return err
		}
	}
	return nil
}

// movieExternalIDs reads TMDb and IMDb ids as (provider, namespace, value).
func movieExternalIDs(raw []string) [][3]string {
	var out [][3]string
	seen := map[string]bool{}
	for _, value := range raw {
		value = strings.TrimPrefix(value, "library:")
		provider, id, ok := strings.Cut(value, ":")
		if !ok || id == "" || seen[value] {
			continue
		}
		seen[value] = true
		switch provider {
		case "tmdb":
			out = append(out, [3]string{"tmdb", "movie", id})
		case "imdb":
			out = append(out, [3]string{"imdb", "title", id})
		case "fixture":
			// The metadata fixture service names its movie fixture:<slug>.
			out = append(out, [3]string{"fixture", "movie", id})
		}
	}
	return out
}

func ensureMovieSlotDefinition(ctx context.Context, tx *store.Tx, slot string) (string, error) {
	id := catalogrow.MovieSlotDefinitionID(slot)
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

// monitoredMoviePlacement is the folder of the monitored movie's first file,
// else its default placement.
func monitoredMoviePlacement(ctx context.Context, tx *store.Tx, m *catalogrow.Movie, itemSlotID int64) (*MoviePlacement, error) {
	first, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.HasLinksWith(catalogfilelink.ItemSlotIDEQ(itemSlotID))).
		Order(ent.Asc(catalogfile.FieldID)).First(ctx)
	if ent.IsNotFound(err) {
		return defaultMoviePlacement(ctx, tx, m.Title, m.Year)
	}
	if err != nil {
		return nil, err
	}
	return &MoviePlacement{RootID: first.RootFolderID, Folder: catalogrow.MovieFolderOf(first.Path)}, nil
}

// defaultMoviePlacement is "<Title> (<Year>)" in the default movie root, or
// nil when there is no default movie root.
func defaultMoviePlacement(ctx context.Context, tx *store.Tx, name string, year int) (*MoviePlacement, error) {
	root, err := tx.Catalog.RootFolder.Query().Where(rootfolder.MediaKindEQ(rootfolder.MediaKindMovie),
		rootfolder.DefaultImportEQ(true)).Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	folder := strings.NewReplacer("/", " ", "\\", " ").Replace(fmt.Sprintf("%s (%d)", name, year))
	return &MoviePlacement{RootID: root.ID, Folder: strings.TrimSpace(folder)}, nil
}

// movieSlotProfile returns the slot's linked quality profile (PRF-084), else
// the oldest movie profile, else zero.
func movieSlotProfile(ctx context.Context, tx *store.Tx, slot string) (int64, error) {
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

// ErrMovieHasNoSlot reports a movie that cannot have a TitleSlot because no
// movie root folder or no movie quality profile exists, or a missing movie.
var ErrMovieHasNoSlot = errors.New("the movie has no library slot: configure a movie root folder and quality profile")

// MovieFileInput describes a file added to a movie's slot.
type MovieFileInput struct {
	RootID      string
	Path        string
	SizeBytes   int64
	MtimeNs     int64
	FileKey     string
	Source      catalogfile.Source
	CandidateID string
	Transfer    catalogfile.Transfer
	// TransferSourceKey is the import source's device:inode (IMP-055).
	TransferSourceKey string
}

// AddMovieFile records a file of the movie in its TitleSlot and links it to
// the movie's ItemSlot. Callers publish the change with MovieFilesChanged.
func AddMovieFile(ctx context.Context, tx *store.Tx, itemID int64, input MovieFileInput) (*ent.CatalogFile, error) {
	m, err := catalogrow.MovieByID(ctx, tx.Catalog, itemID)
	if ent.IsNotFound(err) {
		return nil, ErrMovieHasNoSlot
	}
	if err != nil {
		return nil, err
	}
	create := tx.Catalog.CatalogFile.Create().SetRootFolderID(input.RootID).SetPath(input.Path).
		SetTitleSlotID(m.TitleSlotID).SetSizeBytes(input.SizeBytes).SetMtimeNs(input.MtimeNs).SetSource(input.Source)
	if input.FileKey != "" {
		create.SetFileKey(input.FileKey)
	}
	if input.CandidateID != "" {
		create.SetCandidateID(input.CandidateID)
	}
	file, err := store.FileTransfer{Method: input.Transfer, SourceKey: input.TransferSourceKey}.Apply(create).Save(ctx)
	if err != nil {
		return nil, err
	}
	return file, tx.Catalog.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(m.ItemSlotID).Exec(ctx)
}

// MovieByExternalID resolves a known movie reference, including retired IDs.
func MovieByExternalID(ctx context.Context, db *ent.Client, ref string) (*ent.Item, error) {
	for _, key := range movieExternalIDs([]string{ref}) {
		row, err := db.ExternalID.Query().Where(catalogrow.ExternalIdentity(key[0], key[1], key[2])).
			QueryItem().Where(item.KindEQ(item.KindMovie)).Only(ctx)
		if !ent.IsNotFound(err) {
			return row, err
		}
	}
	return nil, nil
}
