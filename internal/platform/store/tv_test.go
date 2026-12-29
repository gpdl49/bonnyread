package store

import (
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/externalid"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

func openTVTestStore(t *testing.T) *Store {
	t.Helper()
	db, err := Open(t.Context(), t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := db.Close(); err != nil {
			t.Error(err)
		}
	})
	return db
}

func createTVTestSeries(t *testing.T, db *Store, tvdbID int64) *ent.Entity {
	t.Helper()
	row, err := db.CreateTVSeries(t.Context(), TVSeriesInput{
		TVDBID: tvdbID, Title: "Signal Station", SuggestedSeriesType: seriesinfo.SuggestedSeriesTypeDaily,
		OriginalLanguage: "en", Status: entity.StatusContinuing,
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func createTVTestSeason(t *testing.T, db *Store, seriesID, tvdbID int64, number int) *ent.Entity {
	t.Helper()
	row, err := db.CreateTVSeason(t.Context(), TVSeasonInput{
		SeriesID: seriesID, TVDBID: tvdbID, Number: number, Title: "Station broadcasts",
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}

func TestTVEpisodeCatalog(t *testing.T) {
	ctx := t.Context()
	db := openTVTestStore(t)
	series := createTVTestSeries(t, db, 100)
	season := createTVTestSeason(t, db, series.ID, 100, 1)
	specials := createTVTestSeason(t, db, series.ID, 101, 0)

	release := time.Date(2024, 2, 29, 23, 30, 0, 0, time.FixedZone("fixture", -5*3600))
	day := "2024-02-29"
	absolute, sceneSeason, sceneEpisode, sceneAbsolute := 14, 2, 1, 25
	input := TVEpisodeInput{
		SeasonID: season.ID, TVDBID: 100, Title: "Signals", EpisodeNumber: 14, AbsoluteNumber: &absolute,
		AirDate: &day, ReleaseAt: &release, SceneSeason: &sceneSeason,
		SceneEpisode: &sceneEpisode, SceneAbsolute: &sceneAbsolute, UnverifiedScene: true,
	}
	episode, err := db.CreateTVEpisode(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	got, err := db.TVEpisodeByTVDBID(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	node, err := got.Edges.ItemOrErr()
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != episode.ID || got.ID != node.ID || node.Kind != item.KindEpisode ||
		node.ContainerID == nil || *node.ContainerID != season.ID || got.SeasonID != season.ID ||
		got.SeasonNumber != 1 || got.EpisodeNumber != 14 || got.AbsoluteNumber == nil || *got.AbsoluteNumber != absolute ||
		got.SceneSeason == nil || *got.SceneSeason != sceneSeason || got.SceneEpisode == nil || *got.SceneEpisode != sceneEpisode ||
		got.SceneAbsolute == nil || *got.SceneAbsolute != sceneAbsolute || !got.UnverifiedScene {
		t.Fatalf("episode numbering or containment changed: %v, item %v", got, node)
	}
	if got.AirDate == nil || *got.AirDate != day || node.ReleaseAt == nil || !node.ReleaseAt.Equal(release) ||
		node.ReleaseAt.Location() != time.UTC || node.ReleaseAt.Format(time.DateOnly) != "2024-03-01" {
		t.Fatalf("local date %v and UTC instant %v must round trip independently", got.AirDate, node.ReleaseAt)
	}
	// A number change leaves the episode identified by the same item and TVDB ID.
	if err := db.Transact(ctx, func(tx *Tx) error {
		if err := tx.Catalog.Item.UpdateOneID(node.ID).SetSortKey(15).Exec(ctx); err != nil {
			return err
		}
		return tx.Catalog.EpisodeInfo.UpdateOneID(episode.ID).SetEpisodeNumber(15).Exec(ctx)
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := db.TVEpisodeByTVDBID(ctx, 100); err != nil || got.ID != node.ID || got.EpisodeNumber != 15 {
		t.Fatalf("renumbered identity: %v (%v)", got, err)
	}

	special, err := db.CreateTVEpisode(ctx, TVEpisodeInput{
		SeasonID: specials.ID, TVDBID: 200, Title: "Special broadcast", EpisodeNumber: 1,
		AiredBeforeSeason: &sceneEpisode, AiredBeforeEpisode: &absolute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := db.TVEpisodeByTVDBID(ctx, 200); err != nil || got.ID != special.ID || got.SeasonNumber != 0 ||
		got.AiredBeforeSeason == nil || *got.AiredBeforeSeason != 1 ||
		got.AiredBeforeEpisode == nil || *got.AiredBeforeEpisode != 14 || got.AirDate != nil ||
		got.Edges.Item.ReleaseAt != nil {
		t.Fatalf("special round trip: %v (%v)", got, err)
	}
	if got, err := db.TVSeason(ctx, series.ID, 0); err != nil || got.ID != specials.ID || *got.ParentID != series.ID {
		t.Fatalf("season zero lookup: %v (%v)", got, err)
	}
	if got, err := db.TVSeriesByTVDBID(ctx, 100); err != nil || got.ID != series.ID {
		t.Fatalf("series lookup in shared provider namespace: %v (%v)", got, err)
	}
}

func TestTVConstraints(t *testing.T) {
	ctx := t.Context()
	db := openTVTestStore(t)
	first := createTVTestSeries(t, db, 10)
	second := createTVTestSeries(t, db, 20)
	season := createTVTestSeason(t, db, first.ID, 11, 1)
	otherSeason := createTVTestSeason(t, db, second.ID, 21, 1)

	expectConstraint := func(err error) {
		t.Helper()
		if !ent.IsConstraintError(err) {
			t.Fatalf("wanted database constraint, got %v", err)
		}
	}
	_, err := db.CreateTVSeason(ctx, TVSeasonInput{SeriesID: first.ID, TVDBID: 12, Number: 1, Title: "Duplicate season"})
	expectConstraint(err)
	_, err = db.CreateTVSeason(ctx, TVSeasonInput{SeriesID: season.ID, TVDBID: 12, Number: 2, Title: "Nested season"})
	if !ent.IsNotFound(err) {
		t.Fatalf("allowed a season as parent: %v", err)
	}
	_, err = db.CreateTVEpisode(ctx, TVEpisodeInput{SeasonID: first.ID, TVDBID: 30, EpisodeNumber: 1, Title: "Wrong parent"})
	if !ent.IsNotFound(err) {
		t.Fatalf("allowed a series as episode container: %v", err)
	}
	base := TVEpisodeInput{SeasonID: season.ID, TVDBID: 30, EpisodeNumber: 1, Title: "First signal"}
	if _, err := db.CreateTVEpisode(ctx, base); err != nil {
		t.Fatal(err)
	}
	duplicateID := base
	duplicateID.SeasonID = otherSeason.ID
	_, err = db.CreateTVEpisode(ctx, duplicateID)
	expectConstraint(err)
	duplicateNumber := base
	duplicateNumber.TVDBID = 31
	_, err = db.CreateTVEpisode(ctx, duplicateNumber)
	expectConstraint(err)
	if _, err := db.TVEpisodeByTVDBID(ctx, 31); !ent.IsNotFound(err) {
		t.Fatalf("rolling back duplicate numbering left an identifier: %v", err)
	}
	secondSeries := duplicateNumber
	secondSeries.SeasonID = otherSeason.ID
	if _, err := db.CreateTVEpisode(ctx, secondSeries); err != nil {
		t.Fatalf("same numbers on another series: %v", err)
	}

	wrongSeason := base
	wrongSeason.TVDBID, wrongSeason.EpisodeNumber = 32, 2
	wrongSeason.AiredAfterSeason = &base.EpisodeNumber
	_, err = db.CreateTVEpisode(ctx, wrongSeason)
	expectConstraint(err)

	invalidDate := "2025-02-29"
	invalid := base
	invalid.TVDBID, invalid.EpisodeNumber, invalid.AirDate = 33, 3, &invalidDate
	if _, err := db.CreateTVEpisode(ctx, invalid); !ent.IsValidationError(err) {
		t.Fatalf("invalid local calendar date: %v", err)
	}
	if count, err := db.Catalog.Item.Query().Count(ctx); err != nil || count != 2 {
		t.Fatalf("failed create left a catalog item: count %d (%v)", count, err)
	}

	expectConstraint(db.Catalog.Entity.DeleteOne(first).Exec(ctx))
	expectConstraint(db.Catalog.Entity.DeleteOne(season).Exec(ctx))
	if _, err := db.TVEpisodeByTVDBID(ctx, 30); err != nil {
		t.Fatalf("refused delete changed episode lookup: %v", err)
	}

	unreferenced := createTVTestSeries(t, db, 40)
	if err := db.Catalog.Entity.DeleteOne(unreferenced).Exec(ctx); err != nil {
		t.Fatalf("deleting an unreferenced series: %v", err)
	}
	if _, err := db.TVSeriesByTVDBID(ctx, 40); !ent.IsNotFound(err) {
		t.Fatalf("deleted series identifier: %v", err)
	}
	if _, err := db.Catalog.SeriesInfo.Get(ctx, unreferenced.ID); !ent.IsNotFound(err) {
		t.Fatalf("deleted series info: %v", err)
	}

	// The database enforces exactly one owner and one active ID per
	// provider/namespace and node even when using ent directly.
	stored, err := db.Catalog.ExternalID.Query().Where(externalid.ProviderEQ("tvdb"),
		externalid.NamespaceEQ("episode"), externalid.ValueEQ("30")).Only(ctx)
	if err != nil {
		t.Fatal(err)
	}
	makeID := func() *ent.ExternalIDCreate {
		return db.Catalog.ExternalID.Create().SetProvider("tvdb").SetNamespace("episode").SetValue("99")
	}
	expectConstraint(makeID().Exec(ctx))
	expectConstraint(makeID().SetEntityID(first.ID).SetItemID(*stored.ItemID).Exec(ctx))
	expectConstraint(makeID().SetItemID(*stored.ItemID).Exec(ctx))
	if err := makeID().SetItemID(*stored.ItemID).SetState(externalid.StateMerged).SetMergedIntoValue("30").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := db.TVEpisodeByTVDBID(ctx, 99); err != nil || got.ID != *stored.ItemID {
		t.Fatalf("lookup by retained external ID: %v (%v)", got, err)
	}
	if err := db.Catalog.AltTitle.Create().SetTitle("Alias").SetCleanTitle("alias").SetSource(alttitle.SourceXem).
		SetUsage(alttitle.UsageParse).SetItemID(*stored.ItemID).SetEntityID(first.ID).Exec(ctx); !ent.IsConstraintError(err) {
		t.Fatalf("alias with two owners: %v", err)
	}
	if err := db.Catalog.EpisodeInfo.Create().SetID(*stored.ItemID).SetItemID(*stored.ItemID).
		SetSeason(season).SetSeasonNumber(1).SetEpisodeNumber(8).Exec(ctx); !ent.IsConstraintError(err) {
		t.Fatalf("second EpisodeInfo for one item: %v", err)
	}
}

func TestTVLibraryAndScopedTitles(t *testing.T) {
	ctx := t.Context()
	db := openTVTestStore(t)
	series := createTVTestSeries(t, db, 10)
	show, err := db.CreateTVTitle(ctx, TVTitleInput{SeriesID: series.ID, UseSceneNumbering: new(true)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.SeriesInfo.UpdateOneID(series.ID).SetSuggestedSeriesType(seriesinfo.SuggestedSeriesTypeAnime).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	show, err = db.Catalog.Title.Get(ctx, show.ID)
	// The suggested daily type is not applied without a choice (MET-021).
	if err != nil || show.SeriesType == nil || *show.SeriesType != title.SeriesTypeStandard ||
		show.UseSceneNumbering == nil || !*show.UseSceneNumbering {
		t.Fatalf("catalog refresh changed library settings: %v (%v)", show, err)
	}
	if err := db.Catalog.Entity.DeleteOne(series).Exec(ctx); !ent.IsConstraintError(err) {
		t.Fatalf("series referenced by a Title must be retained: %v", err)
	}
	if _, err := db.CreateTVTitle(ctx, TVTitleInput{SeriesID: series.ID}); !ent.IsConstraintError(err) {
		t.Fatalf("duplicate library title: %v", err)
	}
	for _, scope := range []int{0, 2} {
		alt, err := db.CreateTVSceneTitle(ctx, TVSceneTitleInput{
			SeriesID: series.ID, Title: "Signal Network", Source: alttitle.SourceXem, Usage: alttitle.UsageParse, SeasonScope: scope,
		})
		if err != nil {
			t.Fatal(err)
		}
		got, err := db.Catalog.AltTitle.Query().Where(alttitle.EntityIDEQ(series.ID), alttitle.SeasonScopeEQ(scope)).Only(ctx)
		if err != nil || got.ID != alt.ID || *got.SeasonScope != scope {
			t.Fatalf("scope %d: %v (%v)", scope, got, err)
		}
	}
	for _, kind := range []rootfolder.MediaKind{rootfolder.MediaKindTv, rootfolder.MediaKindMovie} {
		if err := db.Catalog.RootFolder.Create().SetID(string(kind)).SetPath("/fixtures/" + string(kind)).
			SetMarker(uuid.New()).SetMediaKind(kind).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	const slotID = "tv-hd"
	if err := db.Catalog.SlotDefinition.Create().SetID(slotID).SetName("HD").SetMediaKind(slotdefinition.MediaKindTv).
		SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("HD").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	input := TVTitleSlotInput{TitleID: show.ID, SlotDefinitionID: slotID, RootFolderID: "movie", Path: "Signal Station", QualityProfileID: 1}
	if _, err := db.CreateTVTitleSlot(ctx, input); !errors.Is(err, ErrTVRootKindMismatch) {
		t.Fatalf("movie root attached to TV Title: %v", err)
	}
	input.RootFolderID = "tv"
	if err := db.Catalog.RootFolder.UpdateOneID("tv").SetSlotDefinitionID("tv-uhd").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CreateTVTitleSlot(ctx, input); !errors.Is(err, ErrTVRootSlotMismatch) {
		t.Fatalf("restricted root accepted a different slot: %v", err)
	}
	if err := db.Catalog.RootFolder.UpdateOneID("tv").SetSlotDefinitionID(slotID).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	traversal := input
	traversal.Path = "../Other Series"
	if _, err := db.CreateTVTitleSlot(ctx, traversal); err == nil {
		t.Fatal("allowed a path outside the root")
	}
	titleSlot, err := db.CreateTVTitleSlot(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if !titleSlot.Monitored || titleSlot.SeasonFolder != nil {
		t.Fatalf("TitleSlot defaults: %v", titleSlot)
	}
	if got, err := db.TVSeasonFolders(ctx, titleSlot.ID); err != nil || !got {
		t.Fatalf("built-in season folders default: %v (%v)", got, err)
	}
	if err := db.Catalog.SlotDefinition.UpdateOneID(slotID).SetSeasonFolder(false).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := db.TVSeasonFolders(ctx, titleSlot.ID); err != nil || got {
		t.Fatalf("inherited season folders: %v (%v)", got, err)
	}
	if err := db.Catalog.TitleSlot.UpdateOne(titleSlot).SetSeasonFolder(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := db.TVSeasonFolders(ctx, titleSlot.ID); err != nil || !got {
		t.Fatalf("overridden season folders: %v (%v)", got, err)
	}
	if _, err := db.CreateTVTitleSlot(ctx, input); !ent.IsConstraintError(err) {
		t.Fatalf("allowed two TitleSlots for one title and slot: %v", err)
	}
	if err := db.Catalog.RootFolder.DeleteOneID("tv").Exec(ctx); !ent.IsConstraintError(err) {
		t.Fatalf("allowed deleting active root: %v", err)
	}
	if err := db.Catalog.Title.DeleteOne(show).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if count, err := db.Catalog.TitleSlot.Query().Count(ctx); err != nil || count != 0 {
		t.Fatalf("TitleSlot cascade: count %d (%v)", count, err)
	}
	if _, err := db.TVSeriesByTVDBID(ctx, 10); err != nil {
		t.Fatalf("removing library Title changed catalog: %v", err)
	}
}
