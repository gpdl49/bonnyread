package tv

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/importing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/profiles"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type SeasonEvaluation struct {
	engine       releaseparser.Engine
	profileGen   int64
	daily        dailyDates
	dailyAired   map[int]bool
	rootID       string
	tvdbID       int64
	providerIDs  []string
	compiled     *evaluate.Compiled
	Target       evaluate.Target
	options      evaluate.Options
	ByNumber     map[int]int // Episode number to index in SeasonTarget.Episodes.
	runtime      map[int]int
	Offer        model.TVPackOffer
	SlotByNumber map[int]int64
	itemByNumber map[int]int64 // Episode number to Item ID.
	placement    *ent.TitleSlot
	sharedFiles  map[int64]bool
}

func (s *Search) loadSeasonEvaluation(ctx context.Context, catalog *ent.Client, titleSlotID, seasonID int64, now time.Time) (*SeasonEvaluation, error) {
	// Finish the catalog snapshot before contacting any indexer. All candidates
	// in the batch must see the same episode numbering and incumbents.
	return evaluation.ReadSnapshot(ctx, catalog, func(snapshot *ent.Client) (*SeasonEvaluation, error) {
		return s.ReadSeasonEvaluation(ctx, snapshot, titleSlotID, seasonID, now, "")
	})
}

func (s *Search) ReadSeasonEvaluation(ctx context.Context, catalog *ent.Client, titleSlotID, seasonID int64, now time.Time, ownGrabID string) (*SeasonEvaluation, error) {
	ctx = evaluation.WithCompiledRules(ctx, &s.rules)
	placement, err := catalog.TitleSlot.Query().Where(titleslot.IDEQ(titleSlotID), titleslot.HasTitleWith(
		title.KindEQ(title.KindSeries), title.MediaKindEQ(title.MediaKindTv))).WithTitle().Only(ctx)
	if err != nil {
		return nil, notFound(err, "TV season placement not found.")
	}
	if err := AuthorizeSeasonPlacement(ctx, catalog, placement, s.authorize); err != nil {
		return nil, err
	}
	libraryTitle := placement.Edges.Title
	seriesID := valueOf(libraryTitle.EntityID)
	season, err := catalog.Entity.Query().Where(entity.IDEQ(seasonID), entity.ParentIDEQ(seriesID),
		entity.KindEQ(entity.KindSeason), entity.CatalogStateEQ(entity.CatalogStateComplete)).Only(ctx)
	if err != nil {
		return nil, notFound(err, "TV season not found in this placement.")
	}
	number := valueOf(season.Number)
	seriesType := valueOf(libraryTitle.SeriesType)
	if seriesType == title.SeriesTypeDaily && !AutomaticEvaluation(ctx) {
		return nil, problem(http.StatusConflict, "conflict", "Search for a daily episode by its air date. A season search does not search each date of the year.")
	}
	if !placement.Monitored || number < 0 || number == 0 && !AutomaticEvaluation(ctx) ||
		(seriesType != title.SeriesTypeStandard && seriesType != title.SeriesTypeDaily) || valueOf(libraryTitle.UseSceneNumbering) {
		return nil, SeasonSearchConflict()
	}
	series, err := SeriesRecord(ctx, catalog, seriesID)
	if err != nil {
		return nil, err
	}
	tvdbID, err := strconv.ParseInt(series.Value, 10, 64)
	if err != nil || tvdbID <= 0 || series.Edges.Entity.CatalogState != entity.CatalogStateComplete {
		return nil, SeasonSearchConflict()
	}

	root, err := catalog.RootFolder.Get(ctx, placement.RootFolderID)
	if err != nil {
		return nil, err
	}

	profile, err := catalog.QualityProfile.Get(ctx, placement.QualityProfileID)
	if err != nil {
		return nil, err
	}
	engine := releaseparser.FeedEngine(ctx, s.engine)
	compiled, err := evaluation.CompileProfileForDomain(ctx, engine, catalog, profile, "tv")
	if err != nil {
		return nil, err
	}
	pack, err := SeasonPackPolicy(placement.PackPolicyOverride)
	if err != nil {
		return nil, err
	}
	aliases, _, err := SceneTitles(ctx, catalog, series.Edges.Entity.ID, number)
	if err != nil {
		return nil, err
	}
	original, err := originalSeriesLanguage(ctx, catalog, seriesID)
	if err != nil {
		return nil, err
	}
	generation, err := evaluation.ProfileGeneration(ctx, catalog)
	if err != nil {
		return nil, err
	}
	ids, err := catalog.ExternalID.Query().Where(externalid.EntityIDEQ(seriesID), externalid.ProviderEQ("tvdb"),
		externalid.NamespaceEQ("series")).Select(externalid.FieldValue).Strings(ctx)
	if err != nil {
		return nil, err
	}
	snapshot := &SeasonEvaluation{engine: engine, profileGen: generation,
		rootID: placement.RootFolderID, tvdbID: tvdbID, providerIDs: ids, compiled: compiled, placement: placement,
		Offer: model.TVPackOffer{TitleSlotID: placement.ID, SeasonID: season.ID, SeasonNumber: number, TVDBID: tvdbID,
			RootID: placement.RootFolderID, RootPath: root.Path, Path: placement.Path, SlotDefinitionID: placement.SlotDefinitionID, QualityProfileID: placement.QualityProfileID},
		Target: evaluate.Target{Item: facts.Item{OriginalLanguage: original}, Season: &evaluate.SeasonTarget{SeriesTitle: series.Edges.Entity.Title, SeriesYear: valueOf(series.Edges.Entity.Year), Aliases: aliases, Season: number, Pack: pack}},
	}
	if snapshot.options, err = EpisodeEvaluationOptions(ctx, catalog, placement, now); err != nil {
		return nil, err
	}
	snapshot.Target.Delay, err = LoadDelayPolicy(ctx, catalog, placement)
	if err != nil {
		return nil, err
	}
	snapshot.Target.SizeDefinitions, err = profiles.MovieSizeDefinitions(ctx, catalog)
	if err != nil {
		return nil, err
	}
	blocklist, err := downloads.LoadBlocklist(ctx, catalog, now)
	if err != nil {
		return nil, err
	}
	snapshot.Target.Blocklisted = blocklist.Lookup
	return snapshot, snapshot.loadEpisodes(ctx, catalog, placement, seasonID, now, ownGrabID)
}

func AuthorizeSeasonPlacement(ctx context.Context, catalog *ent.Client, placement *ent.TitleSlot, authorize func(context.Context, string, access.Target) error) error {
	if AutomaticEvaluation(ctx) {
		return nil // The server's own grab transaction has no principal.
	}
	groups, err := identity.RootLibraryGroups(ctx, catalog, []string{placement.RootFolderID})
	if err != nil {
		return err
	}
	return authorize(ctx, SearchPermission, access.Target{Kind: access.KindTV, LibraryGroups: groups})
}

func SeasonSearchConflict() error {
	return problem(http.StatusConflict, "conflict", "This placement has no eligible standard TV season to search.")
}

// The persisted TitleSlot override uses policy and percent. An empty override
// uses the evaluator's All default.
func SeasonPackPolicy(override map[string]any) (evaluate.PackPolicy, error) {
	if len(override) == 0 {
		return evaluate.PackPolicy{}, nil
	}
	var settings struct {
		Policy  evaluate.PackPolicyKind `json:"policy"`
		Percent int                     `json:"percent"`
	}
	raw, err := json.Marshal(override)
	if err != nil {
		return evaluate.PackPolicy{}, err
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return evaluate.PackPolicy{}, err
	}
	switch settings.Policy {
	case evaluate.PackAny, evaluate.PackAll:
		return evaluate.PackPolicy{Kind: settings.Policy}, nil
	case evaluate.PackThreshold:
		if settings.Percent >= 1 && settings.Percent <= 100 {
			return evaluate.PackPolicy{Kind: settings.Policy, Threshold: settings.Percent}, nil
		}
	}
	return evaluate.PackPolicy{}, problem(http.StatusConflict, "conflict", "This TV placement has an invalid pack policy.")
}

func (snapshot *SeasonEvaluation) loadEpisodes(ctx context.Context, catalog *ent.Client, placement *ent.TitleSlot, seasonID int64, now time.Time, ownGrabID string) error {
	rows, err := catalog.Item.Query().Where(item.ContainerIDEQ(seasonID), item.KindEQ(item.KindEpisode)).
		WithEpisodeInfo().Order(item.ByID()).All(ctx)
	if err != nil {
		return err
	}
	slots, err := catalog.ItemSlot.Query().Where(itemslot.TitleSlotIDEQ(placement.ID), itemslot.SearchHoldEQ(false),
		itemslot.SlotDefinitionIDEQ(placement.SlotDefinitionID), itemslot.HasItemWith(item.ContainerIDEQ(seasonID), item.KindEQ(item.KindEpisode))).All(ctx)
	if err != nil {
		return err
	}
	byItem := make(map[int64]*ent.ItemSlot, len(slots))
	for _, slot := range slots {
		byItem[slot.ItemID] = slot
	}
	season := snapshot.Target.Season
	snapshot.ByNumber = make(map[int]int, len(rows))
	snapshot.runtime = make(map[int]int, len(rows))
	slotEpisodes := make(map[int64]int, len(slots))
	snapshot.SlotByNumber = make(map[int]int64, len(slots))
	snapshot.itemByNumber = make(map[int]int64, len(rows))
	var eligible bool
	var dates []string
	daily := valueOf(placement.Edges.Title.SeriesType) == title.SeriesTypeDaily
	if daily {
		snapshot.dailyAired = make(map[int]bool, len(rows))
	}
	var totalRuntime, knownRuntimes int
	for _, row := range rows {
		info := row.Edges.EpisodeInfo
		if row.CatalogState != item.CatalogStateComplete || info == nil || info.SeasonID != seasonID ||
			info.SeasonNumber != season.Season || info.EpisodeNumber <= 0 || info.UnverifiedScene {
			return SeasonSearchConflict()
		}
		if airDate, ok := dailyAirDate(info); daily && ok {
			snapshot.dailyAired[info.EpisodeNumber] = true
			dates = append(dates, airDate)
		}
		number := info.EpisodeNumber
		if _, duplicate := snapshot.ByNumber[number]; duplicate {
			return SeasonSearchConflict()
		}
		runtime := valueOf(row.RuntimeMin)
		if runtime > 0 {
			totalRuntime += runtime
			knownRuntimes++
		}
		episode := evaluate.SeasonEpisode{Title: row.Title, Episode: number,
			Aired: row.ReleaseAt != nil && !row.ReleaseAt.Add(time.Duration(runtime)*time.Minute).After(now)}
		if slot := byItem[row.ID]; slot != nil {
			episode.Monitored = slot.Monitored
			snapshot.SlotByNumber[number] = slot.ID
			slotEpisodes[slot.ID] = len(season.Episodes)
		}
		eligible = eligible || episode.Monitored && (episode.Aired || AutomaticEvaluation(ctx))
		snapshot.runtime[number] = runtime
		snapshot.itemByNumber[number] = row.ID
		snapshot.ByNumber[number] = len(season.Episodes)
		season.Episodes = append(season.Episodes, episode)
	}
	if !eligible {
		return SeasonSearchConflict()
	}
	if knownRuntimes > 0 {
		snapshot.Target.RuntimeMinutes = totalRuntime / knownRuntimes
	}
	if daily {
		snapshot.daily, err = loadDailyDates(ctx, catalog, valueOf(placement.Edges.Title.EntityID), dates...)
		if err != nil {
			return err
		}
	}
	return snapshot.loadIncumbents(ctx, catalog, slotEpisodes, ownGrabID)
}

func (snapshot *SeasonEvaluation) loadIncumbents(ctx context.Context, catalog *ent.Client, slotEpisodes map[int64]int, ownGrabID string) error {
	slotIDs := make([]int64, 0, len(slotEpisodes))
	for id := range slotEpisodes {
		slotIDs = append(slotIDs, id)
	}
	incumbents, err := loadTVIncumbents(ctx, snapshot.engine, catalog, slotIDs, ownGrabID, snapshot.Target.Item)
	if err != nil {
		return err
	}
	for id, index := range slotEpisodes {
		snapshot.Target.Season.Episodes[index].SlotID = id
		snapshot.Target.Season.Episodes[index].Incumbents = incumbents.bySlot[id]
	}
	snapshot.sharedFiles = incumbents.shared
	snapshot.Target.Imported = incumbents.wasImported
	return nil
}

type tvIncumbents struct {
	bySlot   map[int64][]evaluate.Incumbent
	shared   map[int64]bool
	imported map[string]bool
}

func (inc tvIncumbents) wasImported(release evaluate.Release) bool { return inc.imported[release.ID] }

// loadTVIncumbents takes the same snapshot for an individual episode and
// season-based selection. Ignore a pack revalidating itself, or a manual
// replay of the same in-flight release. Imported releases still deduplicate.
func loadTVIncumbents(ctx context.Context, engine releaseparser.Engine, catalog *ent.Client, slotIDs []int64, own string, language facts.Item) (tvIncumbents, error) {
	out := tvIncumbents{bySlot: make(map[int64][]evaluate.Incumbent), shared: make(map[int64]bool), imported: make(map[string]bool)}
	targets, err := catalog.DownloadTarget.Query().Where(downloadtarget.ItemSlotIDIn(slotIDs...),
		downloadtarget.OutcomeNEQ(downloadtarget.OutcomeSuperseded),
		downloadtarget.HasDownloadWith(download.PhaseNotIn(download.PhaseFailed, download.PhaseAbandoned))).
		WithDownload().Order(downloadtarget.ByDownloadID(), downloadtarget.ByItemSlotID()).All(ctx)
	if err != nil {
		return out, err
	}
	for _, target := range targets {
		row := target.Edges.Download
		if row.Phase == download.PhaseImported {
			out.imported[row.ReleaseID] = true
		} else if target.Outcome == downloadtarget.OutcomePending && row.ID != own && row.ReleaseID != own {
			holder := evaluate.NewIncumbent(engine, "tv", evaluate.InFlight, row.ID, row.ReleaseTitle, valueOf(row.CreatedAt), language)
			importing.ApplyDownloadEvidence(&holder, row, time.Now())
			out.bySlot[target.ItemSlotID] = append(out.bySlot[target.ItemSlotID], holder)
		}
	}

	links, err := catalog.CatalogFileLink.Query().Where(catalogfilelink.ItemSlotIDIn(slotIDs...),
		catalogfilelink.HasFileWith(catalogfile.StateEQ(catalogfile.StatePresent))).
		WithFile(func(q *ent.CatalogFileQuery) {
			q.WithLinks(func(q *ent.CatalogFileLinkQuery) { q.Select(catalogfilelink.FieldItemSlotID) })
		}).Order(catalogfilelink.ByID()).All(ctx)
	if err != nil {
		return out, err
	}
	files := make(map[int64]*ent.CatalogFile)
	for _, link := range links {
		files[link.FileID] = link.Edges.File
	}
	batch := make([]*ent.CatalogFile, 0, len(files))
	for _, file := range files {
		batch = append(batch, file)
	}
	holders, err := importing.FileHolders(ctx, engine, catalog, batch, "tv", language)
	if err != nil {
		return out, err
	}
	for _, link := range links {
		holder := holders[link.FileID]
		for _, other := range link.Edges.File.Edges.Links {
			holder.LinkedSlots = append(holder.LinkedSlots, other.ItemSlotID)
		}
		out.bySlot[link.ItemSlotID] = append(out.bySlot[link.ItemSlotID], holder)
		out.shared[link.ItemSlotID] = out.shared[link.ItemSlotID] || len(link.Edges.File.Edges.Links) > 1
	}
	return out, nil
}
