package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"testing"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

// Monitoring belongs to the episode, not to its number, and new episodes do not
// inherit it.
func TestRefreshTVSeriesPreservesItemSlots(t *testing.T) {
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		must := func(err error) {
			t.Helper()
			if err != nil {
				t.Fatal(err)
			}
		}
		series := mustIngest(t, db, ingestFixture(), true)
		show, err := db.CreateTVTitle(ctx, store.TVTitleInput{SeriesID: series.ID})
		must(err)
		must(db.Catalog.RootFolder.Create().SetID("tv").SetPath("/fixtures/tv").SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).Exec(ctx))
		must(db.Catalog.SlotDefinition.Create().SetID("tv-hd").SetName("HD").SetMediaKind(slotdefinition.MediaKindTv).
			SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("HD").Exec(ctx))
		placement, err := db.CreateTVTitleSlot(ctx, store.TVTitleSlotInput{TitleID: show.ID, SlotDefinitionID: "tv-hd", RootFolderID: "tv",
			Path: "Paper Lighthouse", QualityProfileID: 1})
		must(err)
		for id, monitored := range map[int64]bool{930: true, 931: false, 940: true, 921: true} {
			must(db.Catalog.ItemSlot.Create().SetItemID(tvEpisode(t, db, id).ID).SetTitleSlotID(placement.ID).
				SetSlotDefinitionID("tv-hd").SetMonitored(monitored).SetCoverage(itemslot.CoveragePartial).SetVersion(3).Exec(ctx))
		}
		slots := func() []string {
			t.Helper()
			rows, err := db.Catalog.ItemSlot.Query().Order(ent.Asc(itemslot.FieldID)).All(ctx)
			must(err)
			var out []string
			for _, row := range rows {
				out = append(out, row.String())
			}
			return out
		}
		before := slots()

		// 930 and 931 swap, 940 and 930 trade seasons, 921 is omitted, 941 is new.
		input := ingestFixture()
		input.Seasons[0].Episodes = input.Seasons[0].Episodes[:1]
		first, second, last := input.Seasons[1].Episodes[0], input.Seasons[1].Episodes[1], input.Seasons[2].Episodes[0]
		second.Number, last.Number = 1, 2
		input.Seasons[1].Episodes = []model.TVCatalogEpisode{second, last}
		input.Seasons[2].Episodes = []model.TVCatalogEpisode{first, {TVDBID: 941, Number: 2}}
		mustRefresh(t, db, input)
		checkTVPlace(t, db, 930, tvSeasonRow(t, db, "912"), 1)
		checkTVPlace(t, db, 940, tvSeasonRow(t, db, "911"), 2)

		after := slots()
		if len(before) != 4 || len(after) != 4 {
			t.Fatalf("item slots: %d before, %d after, want 4", len(before), len(after))
		}
		for i := range before {
			if after[i] != before[i] {
				t.Errorf("item slot changed:\n got %s\nwant %s", after[i], before[i])
			}
		}
	})
}
