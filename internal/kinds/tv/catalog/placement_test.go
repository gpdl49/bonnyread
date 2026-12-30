package catalog

import (
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/alttitle"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

func TestTVLibraryAndScopedTitles(t *testing.T) {
	ctx := t.Context()
	db := openTVTestStore(t)
	series := createTVTestSeries(t, db, 10)
	show, err := CreateTVTitle(ctx, db, TVTitleInput{SeriesID: series.ID, UseSceneNumbering: new(true)})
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
	if _, err := CreateTVTitle(ctx, db, TVTitleInput{SeriesID: series.ID}); !ent.IsConstraintError(err) {
		t.Fatalf("duplicate library title: %v", err)
	}
	for _, scope := range []int{0, 2} {
		alt, err := CreateTVSceneTitle(ctx, db, TVSceneTitleInput{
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
	if _, err := CreateTVTitleSlot(ctx, db, input); !errors.Is(err, store.ErrTVRootKindMismatch) {
		t.Fatalf("movie root attached to TV Title: %v", err)
	}
	input.RootFolderID = "tv"
	if err := db.Catalog.RootFolder.UpdateOneID("tv").SetSlotDefinitionID("tv-uhd").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := CreateTVTitleSlot(ctx, db, input); !errors.Is(err, store.ErrTVRootSlotMismatch) {
		t.Fatalf("restricted root accepted a different slot: %v", err)
	}
	if err := db.Catalog.RootFolder.UpdateOneID("tv").SetSlotDefinitionID(slotID).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	traversal := input
	traversal.Path = "../Other Series"
	if _, err := CreateTVTitleSlot(ctx, db, traversal); err == nil {
		t.Fatal("allowed a path outside the root")
	}
	titleSlot, err := CreateTVTitleSlot(ctx, db, input)
	if err != nil {
		t.Fatal(err)
	}
	if !titleSlot.Monitored || titleSlot.SeasonFolder != nil {
		t.Fatalf("TitleSlot defaults: %v", titleSlot)
	}
	if got, err := catalogrow.TVSeasonFolders(ctx, db.Catalog, titleSlot.ID); err != nil || !got {
		t.Fatalf("built-in season folders default: %v (%v)", got, err)
	}
	if err := db.Catalog.SlotDefinition.UpdateOneID(slotID).SetSeasonFolder(false).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := catalogrow.TVSeasonFolders(ctx, db.Catalog, titleSlot.ID); err != nil || got {
		t.Fatalf("inherited season folders: %v (%v)", got, err)
	}
	if err := db.Catalog.TitleSlot.UpdateOne(titleSlot).SetSeasonFolder(true).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := catalogrow.TVSeasonFolders(ctx, db.Catalog, titleSlot.ID); err != nil || !got {
		t.Fatalf("overridden season folders: %v (%v)", got, err)
	}
	if _, err := CreateTVTitleSlot(ctx, db, input); !ent.IsConstraintError(err) {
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
