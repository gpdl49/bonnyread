package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/identity"
	libraryroots "github.com/gpdl49/bonnyread/internal/domain/library/roots"
	"github.com/riverqueue/river/rivertype"

	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"

	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	libraryrepo "github.com/gpdl49/bonnyread/internal/domain/library/repo"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/domain/library/scanning"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	libraryadoption "github.com/gpdl49/bonnyread/internal/domain/library/adoption"
	libraryscan "github.com/gpdl49/bonnyread/internal/domain/library/scan"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/tvdb"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfileextra"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/unmappedfile"
)

type Adoption struct {
	catalogue *Catalogue
	engine    releaseparser.Engine
	roots     *libraryroots.State
	enqueue   func(context.Context, *store.Tx, scanning.Args) (*rivertype.JobRow, error)
}

func NewAdoption(catalogue *Catalogue, engine releaseparser.Engine, roots *libraryroots.State, enqueue func(context.Context, *store.Tx, scanning.Args) (*rivertype.JobRow, error)) *Adoption {
	return &Adoption{catalogue: catalogue, engine: engine, roots: roots, enqueue: enqueue}
}

type AdoptionInput struct {
	Folder     string
	MetadataID string
	RootID     string
}

type AdoptionProposal struct {
	ExternalIDs *[]string
	Folder      string
	Issues      *[]string
	Match       string
	MetadataID  *string
	RootID      string
	SeriesID    *string
	Title       string
	VideoFiles  int
	Year        *int
}

type AdoptionProposals struct{ Proposals []AdoptionProposal }

type AdoptedFile struct {
	Episodes    string
	MediaFileID *string
	Path        string
	Reason      *string
}

type AdoptionResult struct {
	Adopted     []AdoptedFile
	ExtrasAdded int
	Folder      string
	RootID      string
	SeriesID    string
	Unmatched   []AdoptedFile
}

// maxTVHintBytes bounds a tvshow.nfo or .plexmatch read for a proposal.
const maxTVHintBytes = 1 << 20

// visibleTVRoots returns the TV roots in the caller's scope for permission,
// narrowed to rootID when it is set.
func (s *Adoption) visibleTVRoots(ctx context.Context, principal access.Principal, permission, rootID string) ([]*ent.RootFolder, error) {
	scope := access.ScopeFilter(principal, permission)
	query := s.catalogue.db.Catalog.RootFolder.Query().Where(rootfolder.MediaKindEQ(rootfolder.MediaKindTv)).
		Order(ent.Asc(rootfolder.FieldPath), ent.Asc(rootfolder.FieldID))
	if rootID != "" {
		query = query.Where(rootfolder.IDEQ(rootID))
	}
	roots, err := query.All(ctx)
	if err != nil {
		return nil, err
	}
	all, _ := scope.LibraryGroups(access.KindTV)
	visible := make([]*ent.RootFolder, 0, len(roots))
	for _, root := range roots {
		groups, err := identity.RootLibraryGroups(ctx, s.catalogue.db.Catalog, []string{root.ID})
		target := access.Target{Kind: access.KindTV, LibraryGroups: groups}
		if err != nil {
			return nil, err
		}
		if all || scope.Contains(target) {
			visible = append(visible, root)
		}
	}
	return visible, nil
}

// ListTVLibraryImportProposals builds one proposal for each folder of a TV
// root that the last scan listed outside every series folder (IMP-084
// items 1 to 3). It only reads the root.
func (s *Adoption) ListProposals(ctx context.Context, principal access.Principal, rootID string) (AdoptionProposals, error) {
	s.roots.RLock()
	defer s.roots.RUnlock()
	result := AdoptionProposals{Proposals: []AdoptionProposal{}}
	roots, err := s.visibleTVRoots(ctx, principal, "library:read", rootID)
	if err != nil {
		return result, err
	}
	for _, root := range roots {
		rows, err := s.catalogue.db.Catalog.UnmappedFile.Query().Where(unmappedfile.RootIDEQ(root.ID),
			unmappedfile.ReasonEQ(unmappedfile.ReasonNewFolder), unmappedfile.FolderNEQ(".")).
			Order(ent.Asc(unmappedfile.FieldFolder), ent.Asc(unmappedfile.FieldPath)).All(ctx)
		if err != nil || len(rows) == 0 {
			if err != nil {
				return result, err
			}
			continue
		}
		videos := map[string]int{}
		var folders []string
		for _, row := range rows {
			known, err := s.catalogue.db.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(root.ID), catalogfile.PathEQ(row.Path)).Exist(ctx)
			if err != nil {
				return result, err
			}
			if known {
				continue
			}
			if videos[row.Folder] == 0 {
				folders = append(folders, row.Folder)
			}
			videos[row.Folder]++
		}
		dir, _ := scanning.OpenScanRoot(root)
		for _, folder := range folders {
			proposal, err := s.tvImportProposal(ctx, root, dir, folder)
			if err != nil {
				if dir != nil {
					dir.Close()
				}
				return result, err
			}
			proposal.VideoFiles = videos[folder]
			result.Proposals = append(result.Proposals, proposal)
		}
		if dir != nil {
			dir.Close()
		}
	}
	return result, nil
}

// readTVHints reads the series metadata a folder declares. A missing file
// is not an issue; an unreadable or invalid one is.
func readTVHints(dir *os.Root, folder string) (libraryadoption.TVHints, []string) {
	var hints libraryadoption.TVHints
	var issues []string
	if dir == nil {
		return hints, []string{"root_unavailable"}
	}
	read := func(name string) ([]byte, bool) {
		file, err := dir.Open(path.Join(folder, name))
		if errors.Is(err, fs.ErrNotExist) {
			return nil, false
		}
		if err != nil {
			issues = append(issues, "unreadable_metadata")
			return nil, false
		}
		defer file.Close()
		data, err := io.ReadAll(io.LimitReader(file, maxTVHintBytes+1))
		if err != nil || len(data) > maxTVHintBytes {
			issues = append(issues, "unreadable_metadata")
			return nil, false
		}
		return data, true
	}
	if data, ok := read("tvshow.nfo"); ok {
		nfo, err := libraryadoption.ReadTVShowNFO(data)
		if err != nil {
			issues = append(issues, "invalid_metadata")
		} else {
			hints.Merge(nfo)
		}
	}
	if data, ok := read(".plexmatch"); ok {
		hints.Merge(libraryadoption.ReadTVPlexMatch(data))
	}
	return hints, issues
}

func (s *Adoption) tvImportProposal(ctx context.Context, root *ent.RootFolder, dir *os.Root, folder string) (AdoptionProposal, error) {
	hints, issues := readTVHints(dir, folder)
	proposal := AdoptionProposal{RootID: root.ID, Folder: folder, Title: hints.Title, Match: "unmatched"}
	parsed, year := libraryadoption.FolderTitle(path.Base(folder))
	if proposal.Title == "" {
		proposal.Title = parsed
	}
	if hints.Year == 0 {
		hints.Year = year
	}
	if hints.Year != 0 {
		proposal.Year = &hints.Year
	}
	if len(issues) != 0 {
		proposal.Issues = &issues
	}
	if len(hints.IDs) != 0 {
		ids := slices.Clone(hints.IDs)
		proposal.ExternalIDs = &ids
	}
	switch {
	case hints.Conflict():
		proposal.Match = "ambiguous"
	case hints.ID("tvdb") != "" || hints.ID("tmdb") != "":
		proposal.Match = "external_id"
		id := "tvdb:" + hints.ID("tvdb")
		if hints.ID("tvdb") == "" {
			id = "tmdb:" + hints.ID("tmdb")
		}
		proposal.MetadataID = &id
		if series, err := catalogTVSeries(ctx, s.catalogue.db.Catalog, id); err != nil {
			return proposal, err
		} else if series != nil {
			seriesID := strconv.FormatInt(series.ID, 10)
			proposal.SeriesID = &seriesID
		}
	case proposal.Title != "":
		proposal.Match = "title_only"
	}
	return proposal, nil
}

// catalogTVSeries returns the catalog series with a `tvdb:` id, or nil.
// Other ids are resolved through the providers at confirmation.
func catalogTVSeries(ctx context.Context, catalog *ent.Client, metadataID string) (*ent.Entity, error) {
	source, value, _ := strings.Cut(metadataID, ":")
	if source != string(tvdb.SourceID) {
		return nil, nil
	}
	row, err := catalog.ExternalID.Query().Where(externalid.ProviderEQ(string(tvdb.SourceID)),
		externalid.NamespaceEQ(string(metadata.Series)), externalid.ValueEQ(value), externalid.StateEQ(externalid.StateActive),
		externalid.HasEntityWith(entity.KindEQ(entity.KindSeries))).WithEntity().Only(ctx)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return row.Edges.Entity, nil
}

// ConfirmTVLibraryImport adopts an existing series folder in place
// (IMP-084 items 4 and 5, IMP-085, IMP-086). It never writes to the root.
func (s *Adoption) Confirm(ctx context.Context, principal access.Principal, input AdoptionInput) (AdoptionResult, error) {
	var none AdoptionResult
	folder := strings.TrimSuffix(strings.TrimSpace(input.Folder), "/")
	if folder == "" || folder == "." || strings.ContainsAny(folder, "\\\x00") || !fs.ValidPath(folder) {
		return none, problem(http.StatusUnprocessableEntity, "validation_failed", "Choose a folder inside the TV root.")
	}
	s.roots.RLock()
	roots, err := s.visibleTVRoots(ctx, principal, "library:create", input.RootID)
	if err == nil && len(roots) == 0 {
		err = problem(http.StatusNotFound, "not_found", "TV root folder not found.")
	}
	if err != nil {
		s.roots.RUnlock()
		return none, err
	}
	root := roots[0]
	proposed, err := s.catalogue.db.Catalog.UnmappedFile.Query().Where(unmappedfile.RootIDEQ(root.ID), unmappedfile.FolderEQ(folder),
		unmappedfile.ReasonEQ(unmappedfile.ReasonNewFolder)).Exist(ctx)
	if err == nil && !proposed {
		// A repeated confirmation finds the folder already placed.
		proposed, err = s.catalogue.db.Catalog.TitleSlot.Query().Where(titleslot.RootFolderIDEQ(root.ID), titleslot.PathEQ(folder),
			titleslot.HasTitleWith(title.MediaKindEQ(title.MediaKindTv))).Exist(ctx)
	}
	s.roots.RUnlock()
	if err != nil {
		return none, err
	}
	if !proposed {
		return none, problem(http.StatusNotFound, "not_found", "The folder is not a library import proposal. Rescan the TV root first.")
	}

	// The series must be in the catalog before it can be placed.
	series, err := catalogTVSeries(ctx, s.catalogue.db.Catalog, input.MetadataID)
	if err != nil {
		return none, err
	}
	if series == nil {
		if series, _, err = s.catalogue.IngestSeries(ctx, input.MetadataID); err != nil {
			return none, err
		}
	}

	s.roots.RLock()
	defer s.roots.RUnlock()
	dir, issue := scanning.OpenScanRoot(root)
	if issue != "" {
		return none, problem(http.StatusServiceUnavailable, "source_unavailable", "The TV root is unavailable: "+issue+".")
	}
	defer dir.Close()
	listing, err := libraryscan.Walk(ctx, dir, libraryscan.WalkOptions{Scope: folder})
	if err != nil {
		return none, err
	}
	if !slices.ContainsFunc(listing.Entries, func(entry libraryscan.Entry) bool { return entry.Class == libraryscan.ClassVideo }) {
		return none, problem(http.StatusConflict, "conflict", "The folder holds no video files.")
	}
	result := AdoptionResult{SeriesID: strconv.FormatInt(series.ID, 10), RootID: root.ID, Folder: folder,
		Adopted: []AdoptedFile{}, Unmatched: []AdoptedFile{}}
	err = s.catalogue.db.Transact(ctx, func(tx *store.Tx) error {
		placement, err := s.placeAdoptedTVSeries(ctx, tx, root, series, folder, principal.UserID)
		if err != nil {
			return err
		}
		if err := adoptTVFolder(ctx, s.engine, tx, root, placement, listing, principal.UserID, &result); err != nil {
			return err
		}
		// A targeted scan indexes the adopted subtitles (IMP-077) and
		// relists what was left unmapped.
		_, err = s.enqueue(ctx, tx, scanning.Args{RootID: root.ID, Mode: string(libraryscan.ModeTargeted), Scope: folder,
			Trigger: scanning.TriggerLibraryImport})
		return err
	})
	if err != nil {
		return none, err
	}
	return result, nil
}

// placeAdoptedTVSeries places series in folder: the existing placement
// when it is already there, else a new TitleSlot whose path is the folder
// (IMP-085) with a disk_import Intent (DOM-065).
func (s *Adoption) placeAdoptedTVSeries(ctx context.Context, tx *store.Tx, root *ent.RootFolder, series *ent.Entity, folder, user string) (*ent.TitleSlot, error) {
	existing, err := tx.Catalog.TitleSlot.Query().Where(titleslot.SlotDefinitionIDEQ(MonitoringSlotID),
		titleslot.HasTitleWith(title.EntityIDEQ(series.ID), title.MediaKindEQ(title.MediaKindTv))).Only(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, err
	}
	if existing != nil {
		if existing.RootFolderID != root.ID || existing.Path != folder {
			return nil, problem(http.StatusConflict, "tv_series_placed", "This series is already placed in another folder.")
		}
		return existing, nil
	}
	// A series folder never nests inside another or holds one.
	others, err := tx.Catalog.TitleSlot.Query().Where(titleslot.RootFolderIDEQ(root.ID)).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, other := range others {
		if other.Path == folder || strings.HasPrefix(folder, other.Path+"/") || strings.HasPrefix(other.Path, folder+"/") {
			return nil, problem(http.StatusConflict, "conflict", "The folder overlaps the folder of another title.")
		}
	}
	profile, err := ConfiguredProfile(ctx, tx.Catalog)
	if err != nil {
		return nil, err
	}
	placement, err := tvcatalog.EnsureTVMonitoringTitleSlot(ctx, tx, model.TVMonitoringInput{SeriesID: series.ID, QualityProfileID: profile.ID,
		RootFolderID: root.ID, SlotDefinitionID: MonitoringSlotID, Path: folder, IntentRecorded: true})
	if err != nil {
		return nil, tvAdoptionProblem(err)
	}
	owner, err := tx.Catalog.Title.Get(ctx, placement.TitleID)
	if err != nil {
		return nil, err
	}
	if _, err := catalogrow.EnsureTitleIntent(ctx, tx.Catalog, owner, model.OriginDiskImport, MonitoringSlotID, user); err != nil {
		return nil, err
	}
	return placement, nil
}

func tvAdoptionProblem(err error) error {
	switch {
	case errors.Is(err, model.ErrTVMonitoringRootUnavailable), errors.Is(err, model.ErrTVMonitoringSlotUnavailable),
		errors.Is(err, model.ErrTVMonitoringProfileUnavailable), errors.Is(err, model.ErrTVMonitoringPathInvalid):
		return problem(http.StatusConflict, "conflict", "The TV root, slot or profile cannot receive this series: "+err.Error()+".")
	default:
		return err
	}
}

// adoptTVFolder records each video of the folder that names episodes of the
// placement, with its extras, and leaves the rest unmapped. Episode
// monitoring is never changed (IMP-080).
func adoptTVFolder(ctx context.Context, engine releaseparser.Engine, tx *store.Tx, root *ent.RootFolder, placement *ent.TitleSlot, listing libraryscan.Listing,
	user string, result *AdoptionResult) error {
	placements, err := libraryrepo.TVPlacements(ctx, tx.Catalog, root.ID, titleslot.IDEQ(placement.ID))
	if err != nil || len(placements) != 1 {
		if err == nil {
			err = errors.New("the adopted placement disappeared")
		}
		return err
	}
	series := libraryscan.Series{TitleSlotID: placement.ID, Folder: placement.Path, Type: string(placements[0].SeriesType)}
	infos := map[int64]*ent.EpisodeInfo{}
	for _, episode := range placements[0].Episodes {
		series.Episodes = append(series.Episodes, libraryscan.Episode{ItemID: episode.Item.ID, Season: episode.Info.SeasonNumber,
			Number: episode.Info.EpisodeNumber, Absolute: valueOf(episode.Info.AbsoluteNumber), AirDate: valueOf(episode.Info.AirDate)})
		infos[episode.Item.ID] = episode.Info
	}
	entries := slices.Clone(listing.Entries)
	slices.SortFunc(entries, func(a, b libraryscan.Entry) int { return strings.Compare(a.Path, b.Path) })
	named := map[int64]int{}
	identified := map[string][]libraryscan.Episode{}
	for _, entry := range entries {
		if entry.Class != libraryscan.ClassVideo {
			continue
		}
		relative := path.Join(path.Base(placement.Path), strings.TrimPrefix(entry.Path, placement.Path+"/"))
		episodes := libraryscan.IdentifyEpisodes(engine, &series, relative)
		identified[entry.Path] = episodes
		for _, episode := range episodes {
			named[episode.ItemID]++
		}
	}
	owners := map[string]int64{} // adopted video path → catalog file
	var adoptedPaths []string
	actor := contract.Actor{Type: "user", ID: user}
	if user == "" {
		actor = contract.Actor{Type: "system", ID: "library_import"}
	}
	for _, entry := range entries {
		if entry.Class != libraryscan.ClassVideo {
			continue
		}
		episodes := identified[entry.Path]
		ids := make([]int64, 0, len(episodes))
		labels := make([]*ent.EpisodeInfo, 0, len(episodes))
		ambiguous := false
		for _, episode := range episodes {
			ids = append(ids, episode.ItemID)
			labels = append(labels, infos[episode.ItemID])
			ambiguous = ambiguous || named[episode.ItemID] != 1
		}
		row := AdoptedFile{Path: entry.Path, Episodes: episodeLabel(labels)}
		// A repeated confirmation reports files already adopted here.
		if known, err := tx.Catalog.CatalogFile.Query().Where(catalogfile.RootFolderIDEQ(root.ID), catalogfile.PathEQ(entry.Path),
			catalogfile.TitleSlotIDEQ(placement.ID)).Only(ctx); err == nil {
			id := strconv.FormatInt(known.ID, 10)
			row.MediaFileID = &id
			result.Adopted = append(result.Adopted, row)
			owners[entry.Path] = known.ID
			continue
		} else if !ent.IsNotFound(err) {
			return err
		}
		if len(ids) == 0 || ambiguous {
			reason := "unidentified"
			if ambiguous {
				reason = "covered"
			}
			row.Reason = &reason
			result.Unmatched = append(result.Unmatched, row)
			continue
		}
		file, err := tvcatalog.RecordTVFileInPlace(ctx, tx, tvcatalog.TVFileInput{RootID: root.ID, Path: entry.Path, SizeBytes: entry.Size,
			MtimeNs: entry.MtimeNs, FileKey: freeFileKey(ctx, tx.Catalog, entry.Key), Source: catalogfile.SourceLibraryImport,
			Transfer: catalogfile.TransferInPlace, TitleSlotID: placement.ID, EpisodeIDs: ids})
		switch {
		case errors.Is(err, tvcatalog.ErrTVImportSlotCovered), errors.Is(err, tvcatalog.ErrTVImportPathTaken):
			reason := "covered"
			row.Reason = &reason
			result.Unmatched = append(result.Unmatched, row)
			continue
		case err != nil:
			return err
		}
		id := strconv.FormatInt(file.ID, 10)
		row.MediaFileID = &id
		result.Adopted = append(result.Adopted, row)
		owners[entry.Path] = file.ID
		adoptedPaths = append(adoptedPaths, entry.Path)
		if err := notifyTVInPlaceImport(ctx, tx, file, catalogfile.SourceLibraryImport, actor); err != nil {
			return err
		}
	}
	// Extras follow the folder rules of a scan: subtitles are managed,
	// NFO and images are not (IMP-086).
	for _, extra := range libraryscan.MatchExtras(listing.Entries) {
		owner, ok := owners[extra.OwnerPath]
		if !ok {
			continue
		}
		exists, err := tx.Catalog.CatalogFileExtra.Query().Where(catalogfileextra.FileIDEQ(owner), catalogfileextra.PathEQ(extra.Path)).Exist(ctx)
		if err != nil {
			return err
		}
		if exists {
			continue
		}
		create := tx.Catalog.CatalogFileExtra.Create().SetFileID(owner).SetPath(extra.Path).SetKind(catalogfileextra.Kind(extra.Kind)).
			SetManaged(extra.Managed)
		if extra.Kind == libraryscan.ExtraSubtitle {
			create.SetLanguage(extra.Language).SetForced(extra.Forced).SetHearingImpaired(extra.HearingImpaired)
		}
		if err := create.Exec(ctx); err != nil {
			return err
		}
		result.ExtrasAdded++
	}
	// The adopted files are no longer proposals. The rest of the folder is
	// now inside a series folder: the next scan lists it as item_folder.
	if len(adoptedPaths) != 0 {
		if _, err := tx.Catalog.UnmappedFile.Delete().Where(unmappedfile.RootIDEQ(root.ID), unmappedfile.PathIn(adoptedPaths...)).Exec(ctx); err != nil {
			return err
		}
	}
	if _, err := tx.Catalog.UnmappedFile.Update().Where(unmappedfile.RootIDEQ(root.ID), unmappedfile.FolderEQ(placement.Path),
		unmappedfile.ReasonEQ(unmappedfile.ReasonNewFolder)).SetReason(unmappedfile.ReasonItemFolder).Save(ctx); err != nil {
		return err
	}
	return nil
}

// freeFileKey returns key unless another catalog file already records it.
func freeFileKey(ctx context.Context, catalog *ent.Client, key string) string {
	if key == "" {
		return ""
	}
	if taken, err := catalog.CatalogFile.Query().Where(catalogfile.FileKeyEQ(key)).Exist(ctx); err != nil || taken {
		return ""
	}
	return key
}
