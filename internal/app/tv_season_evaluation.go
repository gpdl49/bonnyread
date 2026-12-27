package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/evaluation/facts"
	"github.com/gpdl49/bonnyread/internal/httpapi"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrabtarget"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

type tvSeasonEvaluation struct {
	rootID       string
	tvdbID       int64
	compiled     *evaluate.Compiled
	target       evaluate.Target
	options      evaluate.Options
	byNumber     map[int]int // Episode number to index in SeasonTarget.Episodes.
	runtime      map[int]int
	offer        model.TVPackOffer
	slotByNumber map[int]int64
	itemByNumber map[int]int64 // Episode number to Item ID.
	placement    *ent.TitleSlot
}

func loadTVSeasonEvaluation(ctx context.Context, catalog *ent.Client, titleSlotID, seasonID int64, now time.Time) (*tvSeasonEvaluation, error) {
	// Finish the catalog snapshot before contacting any indexer. All candidates
	// in the batch must see the same episode numbering and incumbents.
	tx, err := catalog.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelSerializable})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	snapshot, err := readTVSeasonEvaluation(ctx, tx.Client(), titleSlotID, seasonID, now, "")
	if err != nil {
		return nil, err
	}
	return snapshot, tx.Commit()
}

func readTVSeasonEvaluation(ctx context.Context, catalog *ent.Client, titleSlotID, seasonID int64, now time.Time, ownGrabID string) (*tvSeasonEvaluation, error) {
	placement, err := catalog.TitleSlot.Query().Where(titleslot.IDEQ(titleSlotID), titleslot.HasTitleWith(
		title.KindEQ(title.KindSeries), title.MediaKindEQ(title.MediaKindTv))).WithTitle().Only(ctx)
	if err != nil {
		return nil, notFound(err, "TV season placement not found.")
	}
	if err := authorizeTVSeasonPlacement(ctx, catalog, placement); err != nil {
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
	if !placement.Monitored || number <= 0 || valueOf(libraryTitle.SeriesType) != title.SeriesTypeStandard || valueOf(libraryTitle.UseSceneNumbering) {
		return nil, tvSeasonSearchConflict()
	}
	series, err := tvSeriesRecord(ctx, catalog, seriesID)
	if err != nil {
		return nil, err
	}
	tvdbID, err := strconv.ParseInt(series.Value, 10, 64)
	if err != nil || tvdbID <= 0 || series.Edges.Entity.CatalogState != entity.CatalogStateComplete {
		return nil, tvSeasonSearchConflict()
	}

	root, err := catalog.RootFolder.Get(ctx, placement.RootFolderID)
	if err != nil {
		return nil, err
	}

	profile, err := catalog.QualityProfile.Get(ctx, placement.QualityProfileID)
	if err != nil {
		return nil, err
	}
	compiled, err := compileProfileForDomain(ctx, catalog, profile, "tv")
	if err != nil {
		return nil, err
	}
	pack, err := tvSeasonPackPolicy(placement.PackPolicyOverride)
	if err != nil {
		return nil, err
	}
	aliases, _, err := tvSceneTitles(ctx, catalog, series.Edges.Entity.ID, number)
	if err != nil {
		return nil, err
	}
	snapshot := &tvSeasonEvaluation{
		rootID: placement.RootFolderID, tvdbID: tvdbID, compiled: compiled, placement: placement,
		offer: model.TVPackOffer{TitleSlotID: placement.ID, SeasonID: season.ID, SeasonNumber: number, TVDBID: tvdbID,
			RootID: placement.RootFolderID, RootPath: root.Path, Path: placement.Path, SlotDefinitionID: placement.SlotDefinitionID, QualityProfileID: placement.QualityProfileID},
		target: evaluate.Target{Season: &evaluate.SeasonTarget{SeriesTitle: series.Edges.Entity.Title, Aliases: aliases, Season: number, Pack: pack}},
	}
	if snapshot.options, err = tvEvaluationOptions(ctx, catalog, placement, now); err != nil {
		return nil, err
	}
	snapshot.target.SizeDefinitions, err = movieSizeDefinitions(ctx, catalog)
	if err != nil {
		return nil, err
	}
	blocklist, err := loadBlocklist(ctx, catalog, now)
	if err != nil {
		return nil, err
	}
	snapshot.target.Blocklisted = blocklist.lookup
	return snapshot, snapshot.loadEpisodes(ctx, catalog, placement, seasonID, now, ownGrabID)
}

func authorizeTVSeasonPlacement(ctx context.Context, catalog *ent.Client, placement *ent.TitleSlot) error {
	if automaticTVEvaluation(ctx) {
		return nil // The server's own grab transaction has no principal.
	}
	groups, err := rootLibraryGroups(ctx, catalog, []string{placement.RootFolderID})
	if err != nil {
		return err
	}
	return authorizeTarget(ctx, tvSearchPermission, httpapi.Target{Kind: httpapi.KindTV, LibraryGroups: groups})
}

func tvSeasonSearchConflict() error {
	return problem(http.StatusConflict, "conflict", "This placement has no eligible standard TV season to search.")
}

// The persisted TitleSlot override uses policy and percent. An empty override
// uses the evaluator's All default.
func tvSeasonPackPolicy(override map[string]any) (evaluate.PackPolicy, error) {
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

func (snapshot *tvSeasonEvaluation) loadEpisodes(ctx context.Context, catalog *ent.Client, placement *ent.TitleSlot, seasonID int64, now time.Time, ownGrabID string) error {
	rows, err := catalog.Item.Query().Where(item.ContainerIDEQ(seasonID), item.KindEQ(item.KindEpisode)).
		WithEpisodeInfo().Order(item.ByID()).All(ctx)
	if err != nil {
		return err
	}
	slots, err := catalog.ItemSlot.Query().Where(itemslot.TitleSlotIDEQ(placement.ID),
		itemslot.SlotDefinitionIDEQ(placement.SlotDefinitionID), itemslot.HasItemWith(item.ContainerIDEQ(seasonID), item.KindEQ(item.KindEpisode))).All(ctx)
	if err != nil {
		return err
	}
	byItem := make(map[int64]*ent.ItemSlot, len(slots))
	for _, slot := range slots {
		byItem[slot.ItemID] = slot
	}
	season := snapshot.target.Season
	snapshot.byNumber = make(map[int]int, len(rows))
	snapshot.runtime = make(map[int]int, len(rows))
	slotEpisodes := make(map[int64]int, len(slots))
	snapshot.slotByNumber = make(map[int]int64, len(slots))
	snapshot.itemByNumber = make(map[int]int64, len(rows))
	var eligible bool
	var totalRuntime, knownRuntimes int
	for _, row := range rows {
		info := row.Edges.EpisodeInfo
		if row.CatalogState != item.CatalogStateComplete || info == nil || info.SeasonID != seasonID ||
			info.SeasonNumber != season.Season || info.EpisodeNumber <= 0 || info.UnverifiedScene {
			return tvSeasonSearchConflict()
		}
		number := info.EpisodeNumber
		if _, duplicate := snapshot.byNumber[number]; duplicate {
			return tvSeasonSearchConflict()
		}
		runtime := valueOf(row.RuntimeMin)
		if runtime > 0 {
			totalRuntime += runtime
			knownRuntimes++
		}
		episode := evaluate.SeasonEpisode{Episode: number,
			Aired: row.ReleaseAt != nil && !row.ReleaseAt.Add(time.Duration(runtime)*time.Minute).After(now)}
		if slot := byItem[row.ID]; slot != nil {
			episode.Monitored = slot.Monitored
			snapshot.slotByNumber[number] = slot.ID
			slotEpisodes[slot.ID] = len(season.Episodes)
		}
		eligible = eligible || episode.Monitored && episode.Aired
		snapshot.runtime[number] = runtime
		snapshot.itemByNumber[number] = row.ID
		snapshot.byNumber[number] = len(season.Episodes)
		season.Episodes = append(season.Episodes, episode)
	}
	if !eligible {
		return tvSeasonSearchConflict()
	}
	if knownRuntimes > 0 {
		snapshot.target.RuntimeMinutes = totalRuntime / knownRuntimes
	}
	return snapshot.loadIncumbents(ctx, catalog, placement, slotEpisodes, ownGrabID)
}

func (snapshot *tvSeasonEvaluation) loadIncumbents(ctx context.Context, catalog *ent.Client, placement *ent.TitleSlot, slotEpisodes map[int64]int, ownGrabID string) error {
	slotIDs := make([]int64, 0, len(slotEpisodes))
	for id := range slotEpisodes {
		slotIDs = append(slotIDs, id)
	}
	targets, err := catalog.DownloadTarget.Query().Where(downloadtarget.ItemSlotIDIn(slotIDs...)).
		WithDownload().Order(downloadtarget.ByDownloadID(), downloadtarget.ByItemSlotID()).All(ctx)
	if err != nil {
		return err
	}
	episodes := snapshot.target.Season.Episodes
	imported := map[string]bool{}
	importedTitles := map[string]string{}
	for _, target := range targets {
		episode, row := &episodes[slotEpisodes[target.ItemSlotID]], target.Edges.Download
		switch {
		case row.Phase == download.PhaseImported:
			imported[row.ReleaseID] = true
			if valueOf(row.RootFolderID) == placement.RootFolderID && row.LibraryPath != "" {
				importedTitles[row.LibraryPath] = row.ReleaseTitle
			}
		case row.Phase == download.PhaseFailed, row.Phase == download.PhaseAbandoned, target.Outcome != downloadtarget.OutcomePending:
			// Failed and abandoned attempts (a vanished torrent, an
			// unavailable client) and resolved targets neither occupy the
			// slot nor represent a file (EVL-061).
		default:
			// A pending target of a non-terminal Download (EVL-061).
			episode.Incumbents = append(episode.Incumbents, evaluate.NewIncumbent(evaluate.InFlight, row.ID,
				row.ReleaseTitle, valueOf(row.CreatedAt), facts.Item{}))
		}
	}
	snapshot.target.Imported = func(release evaluate.Release) bool { return imported[release.ID] }

	query := catalog.TVPackGrabTarget.Query().Where(tvpackgrabtarget.ItemSlotIDIn(slotIDs...))
	if ownGrabID != "" {
		query.Where(tvpackgrabtarget.GrabIDNEQ(ownGrabID))
	}
	claims, err := query.WithGrab().Order(tvpackgrabtarget.ByID()).All(ctx)
	if err != nil {
		return err
	}
	for _, claim := range claims {
		grab := claim.Edges.Grab
		episode := &episodes[slotEpisodes[claim.ItemSlotID]]
		episode.Incumbents = append(episode.Incumbents, evaluate.NewIncumbent(evaluate.InFlight, grab.ID,
			grab.ReleaseTitle, grab.CreatedAt, facts.Item{}))
	}

	links, err := catalog.CatalogFileLink.Query().Where(catalogfilelink.ItemSlotIDIn(slotIDs...),
		catalogfilelink.HasFileWith(catalogfile.TitleSlotIDEQ(placement.ID), catalogfile.RootFolderIDEQ(placement.RootFolderID),
			catalogfile.StateEQ(catalogfile.StatePresent))).WithFile().Order(catalogfilelink.ByID()).All(ctx)
	if err != nil {
		return err
	}
	for _, link := range links {
		file := link.Edges.File
		name, found := importedTitles[file.Path]
		if !found {
			name = strings.TrimSuffix(filepath.Base(file.Path), filepath.Ext(file.Path))
		}
		episode := &episodes[slotEpisodes[link.ItemSlotID]]
		incumbent := evaluate.NewIncumbent(evaluate.File, strconv.FormatInt(file.ID, 10), name, file.CreatedAt, facts.Item{})
		withProbe(ctx, catalog, file, &incumbent)
		episode.Incumbents = append(episode.Incumbents, incumbent)
	}
	return nil
}
