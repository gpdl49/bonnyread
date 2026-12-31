package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"

	"context"
	"io/fs"
	"path/filepath"
	"slices"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/importing/fileclass"
	importpipeline "github.com/gpdl49/bonnyread/internal/domain/importing/pipeline"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/kinds/tv/importplan"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type PackImportSnapshot struct {
	root       *ent.RootFolder
	auth       tvimportplan.Authorization
	current    tvimportplan.Snapshot
	gains      map[int64]*ent.ItemSlot // catalog Item ID to claimed ItemSlot
	samples    map[int64]packSampleInput
	refused    map[int64]string
	settled    map[int64]bool
	replaces   map[int64][]int64
	oldQuality map[int64]string
}

func (work PackImportAttempt) snapshot(ctx context.Context, tx *store.Tx, row *ent.Download) (*PackImportSnapshot, error) {
	if !MatchesPackReservation(row) {
		return nil, ErrPackStale
	}
	pack := row.Edges.TvPack
	offer := pack.OfferSnapshot
	catalog := tx.Catalog
	groups, err := identity.RootLibraryGroups(ctx, catalog, []string{pack.RootFolderID})
	if err != nil {
		return nil, err
	}
	ctx, err = work.app.search.PackAuthority(ctx, catalog, pack, access.Target{Kind: access.KindTV, LibraryGroups: groups})
	if err != nil {
		return nil, err
	}
	if err := tvcatalog.ValidateTVMonitoringBindings(ctx, tx, model.TVMonitoringInput{
		RootFolderID: offer.RootID, SlotDefinitionID: offer.SlotDefinitionID, QualityProfileID: offer.QualityProfileID, Path: offer.Path,
	}); err != nil {
		return nil, err
	}
	// Use season evaluation's current catalog eligibility and canonical
	// numbering. The journal holds the authorized gains across partial imports.
	evaluation, err := work.app.search.ReadSeasonEvaluation(ctx, catalog, pack.TitleSlotID, pack.SeasonID, work.app.ports.Clock(), row.ID)
	if err != nil {
		return nil, err
	}
	if err := work.app.search.rebaseReservedPack(ctx, catalog, evaluation, offer, row.ID, work.app.ports.Clock()); err != nil {
		return nil, err
	}
	current := evaluation.Offer
	current.FullSeason, current.Targets = offer.FullSeason, offer.Targets
	if !SamePackOffer(*offer, current) || offer.FullSeason && len(evaluation.ByNumber) != len(offer.Targets) {
		return nil, ErrPackStale
	}
	decision, err := validateTVPackImportDecision(ctx, catalog, row, evaluation)
	if err != nil {
		return nil, err
	}
	slot, err := catalog.TitleSlot.Query().Where(titleslot.IDEQ(pack.TitleSlotID)).WithRootFolder().WithTitle().WithSlotDefinition().Only(ctx)
	if err != nil {
		return nil, err
	}
	root, folder := slot.Edges.RootFolder, slot.Path
	if offer.IdentityFolded {
		root, err = catalog.RootFolder.Get(ctx, pack.RootFolderID)
		if err != nil {
			return nil, err
		}
		folder = pack.PlacementPath
		if root.Path != offer.RootPath {
			return nil, ErrImportRoot
		}
	}
	if root.Marker == uuid.Nil ||
		placement.OverlappingRoots(root.Path, work.app.runtime.StateDir) || placement.OverlappingRoots(root.Path, work.app.runtime.DownloadDir) {
		return nil, ErrImportRoot
	}
	series, err := catalog.Entity.Get(ctx, valueOf(slot.Edges.Title.EntityID))
	if err != nil {
		return nil, err
	}
	preference := slot.SeasonFolder
	if preference == nil {
		preference = slot.Edges.SlotDefinition.SeasonFolder
	}
	// The TitleSlot's scheme, else the root's, else the built-in (DOM-044).
	scheme, err := namingsvc.ResolveTVScheme(ctx, catalog, slot)
	if err != nil {
		return nil, err
	}
	if namingsvc.HasNamingErrors(namingsvc.NamingIssues(namingscheme.KindTv, scheme.Templates, scheme.Options)) {
		return nil, ErrImportName
	}
	seriesType := naming.SeriesStandard
	if kind := slot.Edges.Title.SeriesType; kind != nil {
		seriesType = naming.SeriesType(*kind)
	}
	snapshot := &PackImportSnapshot{root: root, gains: make(map[int64]*ent.ItemSlot), refused: make(map[int64]string), replaces: make(map[int64][]int64), oldQuality: make(map[int64]string), settled: make(map[int64]bool)}
	snapshot.current = tvimportplan.Snapshot{
		Series:   naming.Series{Type: seriesType, Title: series.Title, Year: valueOf(series.Year)},
		SeasonID: pack.SeasonID, Season: offer.SeasonNumber, TitleSlotID: slot.ID,
		RootID: root.ID, SeriesPath: folder, SeasonFolder: preference == nil || *preference,
		Templates: namingsvc.TVSchemeTemplates(scheme), Options: namingsvc.RendererOptions(scheme.Options), KeepFilename: !scheme.Options.Rename,
	}
	aliases, err := catalog.AltTitle.Query().Where(alttitle.EntityIDEQ(series.ID),
		alttitle.Or(alttitle.SeasonScopeIsNil(), alttitle.SeasonScopeEQ(offer.SeasonNumber))).All(ctx)
	if err != nil {
		return nil, err
	}
	for _, alias := range aliases {
		snapshot.current.Aliases = append(snapshot.current.Aliases, alias.Title)
	}
	if series.Year != nil {
		for _, name := range append([]string{series.Title}, snapshot.current.Aliases...) {
			snapshot.current.Aliases = append(snapshot.current.Aliases, name+" "+strconv.Itoa(*series.Year))
		}
	}
	episodeQuery := catalog.Item.Query().Where(item.KindEQ(item.KindEpisode), item.CatalogStateNEQ(item.CatalogStateTombstoned))
	payloadNumbers := map[int64]int{}
	if offer.IdentityFolded {
		ids := make([]int64, 0, len(offer.Targets))
		for _, target := range offer.Targets {
			id := evaluation.itemByNumber[target.Episode]
			payloadNumbers[id] = target.Episode
			ids = append(ids, id)
		}
		episodeQuery.Where(item.IDIn(ids...))
		if offer.IdentityTitle != "" {
			snapshot.current.Aliases = append(snapshot.current.Aliases, offer.IdentityTitle)
		}
	} else {
		episodeQuery.Where(item.ContainerIDEQ(pack.SeasonID))
	}
	episodes, err := episodeQuery.WithEpisodeInfo().All(ctx)
	if err != nil {
		return nil, err
	}
	snapshot.samples = make(map[int64]packSampleInput, len(episodes))
	for _, episode := range episodes {
		info := episode.Edges.EpisodeInfo
		number := info.EpisodeNumber
		if offer.IdentityFolded {
			var pinned bool
			number, pinned = payloadNumbers[episode.ID]
			if !pinned {
				continue
			}
		}
		snapshot.samples[episode.ID] = packSampleInput{expected: valueOf(episode.RuntimeMin), special: info.SeasonNumber == 0}
		snapshot.current.Episodes = append(snapshot.current.Episodes, tvimportplan.Episode{
			EpisodeRef: tvimportplan.EpisodeRef{ItemID: episode.ID, Number: number}, Title: episode.Title,
			Absolute: info.AbsoluteNumber, AirDate: valueOf(info.AirDate),
		})
	}
	snapshot.auth = tvimportplan.Authorization{
		ReleaseTitle: row.ReleaseTitle, SkipMixedGain: true, TitleSlotID: slot.ID, SeasonID: pack.SeasonID, Season: offer.SeasonNumber,
	}
	// The offer lists every covered episode; only the gain episodes are the
	// Download's targets (D30), and files of the others are skipped.
	for _, target := range offer.Targets {
		i, found := evaluation.ByNumber[target.Episode]
		if !found || evaluation.SlotByNumber[target.Episode] != target.ItemSlotID {
			return nil, ErrPackStale
		}
		episode := evaluation.Target.Season.Episodes[i]
		if !episode.Monitored || !episode.Aired {
			return nil, ErrPackStale
		}
		targetSlot, err := catalog.ItemSlot.Get(ctx, target.ItemSlotID)
		if err != nil {
			return nil, err
		}
		snapshot.auth.Covered = append(snapshot.auth.Covered, tvimportplan.EpisodeRef{ItemID: targetSlot.ItemID, Number: target.Episode})
		if target.Gain {
			snapshot.auth.Gain = append(snapshot.auth.Gain, targetSlot.ItemID)
			snapshot.gains[targetSlot.ItemID] = targetSlot
			snapshot.replaces[targetSlot.ID] = evaluation.packFileIDs(target.Episode)
			for _, holder := range episode.Incumbents {
				if holder.Kind == evaluate.File {
					id, _ := strconv.ParseInt(holder.ID, 10, 64)
					snapshot.oldQuality[id] = holder.Quality.Quality
				}
			}
			if code := decision.GainRefusals[target.Episode]; code != "" {
				snapshot.refused[targetSlot.ID] = string(code)
			}
		}
	}
	for _, target := range row.Edges.Targets {
		if target.Outcome == downloadtarget.OutcomeRejected {
			snapshot.settled[target.ItemSlotID] = true
			snapshot.refused[target.ItemSlotID] = valueOf(target.Reason)
		}
	}
	return snapshot, nil
}

// A pack describes the numbering of the payload when it was grabbed. The
// fold may change those numbers locally, but the slots remain authoritative.
func (s *Search) rebaseReservedPack(ctx context.Context, client *ent.Client, evaluation *SeasonEvaluation, offer *model.TVPackOffer, grabID string, now time.Time) error {
	if slices.Contains(evaluation.providerIDs, strconv.FormatInt(offer.TVDBID, 10)) {
		evaluation.Offer.TVDBID = offer.TVDBID
	}
	if !offer.IdentityFolded {
		return nil
	}
	seasonViews := map[int64]*SeasonEvaluation{offer.SeasonID: evaluation}
	episodes := make([]evaluate.SeasonEpisode, 0, len(offer.Targets))
	byNumber, slotByNumber := make(map[int]int), make(map[int]int64)
	runtime, items := make(map[int]int), make(map[int]int64)
	for _, target := range offer.Targets {
		slot, err := client.ItemSlot.Query().Where(itemslot.IDEQ(target.ItemSlotID)).
			WithItem(func(q *ent.ItemQuery) { q.WithEpisodeInfo() }).Only(ctx)
		if err != nil {
			return err
		}
		info := slot.Edges.Item.Edges.EpisodeInfo
		if slot.TitleSlotID != offer.TitleSlotID || info == nil || info.ProviderDeleted {
			return ErrPackStale
		}
		view := seasonViews[info.SeasonID]
		if view == nil {
			view, err = s.ReadSeasonEvaluation(ctx, client, offer.TitleSlotID, info.SeasonID, now, grabID)
			if err != nil {
				return err
			}
			seasonViews[info.SeasonID] = view
		}
		current := info.EpisodeNumber
		index, ok := view.ByNumber[current]
		if !ok || view.SlotByNumber[current] != slot.ID {
			return ErrPackStale
		}
		episode := view.Target.Season.Episodes[index]
		episode.Episode = target.Episode
		byNumber[target.Episode] = len(episodes)
		slotByNumber[target.Episode] = target.ItemSlotID
		runtime[target.Episode] = view.runtime[current]
		items[target.Episode] = slot.ItemID
		episodes = append(episodes, episode)
	}
	evaluation.Target.Season.Episodes = episodes
	evaluation.Target.Season.Season = offer.SeasonNumber
	if offer.IdentityTitle != "" {
		evaluation.Target.Season.Aliases = append(evaluation.Target.Season.Aliases, offer.IdentityTitle)
	}
	// Preserve the original import destination while using the surviving
	// slot's permissions, eligibility and current evaluation profile.
	evaluation.Offer.RootID, evaluation.Offer.RootPath, evaluation.Offer.Path = offer.RootID, offer.RootPath, offer.Path
	evaluation.Offer.SeasonNumber, evaluation.Offer.QualityProfileID = offer.SeasonNumber, offer.QualityProfileID
	evaluation.ByNumber, evaluation.SlotByNumber = byNumber, slotByNumber
	evaluation.runtime, evaluation.itemByNumber = runtime, items
	return nil
}

// Re-evaluate with the current profile and blocklist. A file recorded by
// this pack is ignored only as an incumbent of its own authorized slots.
func validateTVPackImportDecision(ctx context.Context, catalog *ent.Client, row *ent.Download, current *SeasonEvaluation) (evaluate.Decision, error) {
	pack := row.Edges.TvPack
	source, err := managed.ReadIndexer(ctx, catalog, valueOf(row.IndexerID))
	if err != nil {
		return evaluate.Decision{}, err
	}
	link, err := safeTVPackURL(source, packProtocol(row), row.NzbURL)
	if err != nil || link != row.NzbURL || !PackIndexerEnabled(ctx, source) || managed.ManagedResultIndexer(row.ReleaseID) != source.ID {
		return evaluate.Decision{}, ErrPackStale
	}
	journal, err := ReadPackJournal(ctx, catalog, row.ID)
	if err != nil {
		return evaluate.Decision{}, err
	}
	for _, op := range journal {
		if op.FileID == nil {
			continue
		}
		file, err := catalog.CatalogFile.Get(ctx, *op.FileID)
		if ent.IsNotFound(err) {
			continue
		}
		if err != nil {
			return evaluate.Decision{}, err
		}
		if file.RootFolderID != pack.RootFolderID || valueOf(file.TitleSlotID) != pack.TitleSlotID ||
			file.Path != op.LibraryPath || valueOf(file.Sha256) != op.Sha256 {
			continue
		}
		fileID := strconv.FormatInt(file.ID, 10)
		for _, target := range pack.OfferSnapshot.Targets {
			if i, found := current.ByNumber[target.Episode]; found && target.Gain && slices.Contains(op.ItemSlotIds, target.ItemSlotID) {
				ep := &current.Target.Season.Episodes[i]
				ep.Incumbents = slices.DeleteFunc(ep.Incumbents, func(entry evaluate.Incumbent) bool {
					return entry.Kind == evaluate.File && entry.ID == fileID
				})
			}
		}
	}
	offer := pack.OfferSnapshot
	current.limitPackGains(offer, true)
	current.Target.Season.Importing = true
	decision := current.Evaluate(ctx, source, packEvaluationRelease(model.Release{
		ID: row.ReleaseID, Title: row.ReleaseTitle, SizeBytes: valueOf(row.ReleaseSizeBytes),
		Protocol: packProtocol(row), NZBURL: link, Metadata: row.ReleaseMetadata, TVPack: offer,
	}, source))
	if decision.ReleaseID != row.ReleaseID || decision.Verdict != evaluate.Accept ||
		decision.FullSeason != offer.FullSeason || len(decision.Episodes) != len(offer.Targets) {
		return evaluate.Decision{}, ErrPackStale
	}
	for _, target := range offer.Targets {
		if !slices.Contains(decision.Episodes, target.Episode) {
			return evaluate.Decision{}, ErrPackStale
		}
	}
	return decision, nil
}

// MatchesPackReservation checks a pack Download (read with downloadrow.ReadTVPack)
// against its offer snapshot: the provenance agrees with the offer, and the
// Download's targets are exactly the offer's gain episodes (D30).
func MatchesPackReservation(row *ent.Download) bool {
	pack := row.Edges.TvPack
	if pack == nil || pack.OfferSnapshot == nil {
		return false
	}
	offer := pack.OfferSnapshot
	gains := slices.Sorted(slices.Values(tvcatalog.TVPackGainSlots(offer)))
	targets := make([]int64, 0, len(row.Edges.Targets))
	for _, target := range row.Edges.Targets {
		targets = append(targets, target.ItemSlotID)
	}
	slices.Sort(targets)
	return offer.RootID == pack.RootFolderID && offer.Path == pack.PlacementPath &&
		offer.TitleSlotID == pack.TitleSlotID && offer.SeasonID == pack.SeasonID && offer.FullSeason == pack.FullSeason &&
		len(gains) > 0 && slices.Equal(gains, targets)
}

func listPackPayload(ctx context.Context, roots PackFiles, directory string) ([]tvimportplan.Entry, error) {
	var entries []tvimportplan.Entry
	err := roots.WalkDownload(directory, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "." {
			return ctx.Err()
		}
		payload := tvimportplan.Entry{Path: filepath.ToSlash(name), Mode: entry.Type()}
		if !entry.IsDir() {
			switch fileclass.Of(payload.Path, fileclass.TV) {
			case fileclass.Dangerous:
				return packCheckRefusal(importpipeline.DangerousFile)
			case fileclass.Executable:
				return packCheckRefusal(importpipeline.ExecutableFile)
			case fileclass.Sample:
				payload.Sample = true
			}
		}
		entries = append(entries, payload)
		return ctx.Err()
	})
	return entries, err
}

// foldedPackPlacement lets an existing reservation finish at its pinned root
// and path when a provider fold changes its slot's current placement.
func foldedPackPlacement(pack *ent.TVPackDownload) bool {
	return pack.OfferSnapshot != nil && pack.OfferSnapshot.IdentityFolded
}
