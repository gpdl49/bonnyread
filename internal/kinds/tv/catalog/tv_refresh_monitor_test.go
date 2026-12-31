package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"testing"
	"time"

	"github.com/google/uuid"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"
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
		show, err := CreateTVTitle(ctx, db, TVTitleInput{SeriesID: series.ID})
		must(err)
		must(db.Catalog.RootFolder.Create().SetID("tv").SetPath("/fixtures/tv").SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).Exec(ctx))
		must(db.Catalog.SlotDefinition.Create().SetID("tv-hd").SetName("HD").SetMediaKind(slotdefinition.MediaKindTv).
			SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("HD").Exec(ctx))
		placement, err := CreateTVTitleSlot(ctx, db, TVTitleSlotInput{TitleID: show.ID, SlotDefinitionID: "tv-hd", RootFolderID: "tv",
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

func TestLateFollowMembersAreHeld(t *testing.T) {
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		series := mustIngest(t, db, ingestFixture(), true)
		show, err := CreateTVTitle(ctx, db, TVTitleInput{SeriesID: series.ID})
		if err != nil {
			t.Fatal(err)
		}
		c := db.Catalog
		c.RootFolder.Create().SetID("late-tv").SetPath("/fixtures/late-tv").SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).ExecX(ctx)
		c.SlotDefinition.Create().SetID("late-tv").SetName("HD").SetMediaKind(slotdefinition.MediaKindTv).
			SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("HD").ExecX(ctx)
		_, err = CreateTVTitleSlot(ctx, db, TVTitleSlotInput{TitleID: show.ID, SlotDefinitionID: "late-tv", RootFolderID: "late-tv",
			Path: "Paper Lighthouse", QualityProfileID: 1})
		if err != nil {
			t.Fatal(err)
		}
		err = db.Transact(ctx, func(tx *store.Tx) error {
			_, _, err := EnsureTVFollow(ctx, tx, series.ID, "late-tv", TVFollowPolicy{Admission: "all", Monitor: "all", SearchOnAdd: true}, false)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		input := ingestFixture()
		past := time.Now().UTC().AddDate(0, 0, -20) // An air time can move the release a day later.
		input.Seasons[1].Episodes[0].Number = 4
		input.Seasons[1].Episodes = append(input.Seasons[1].Episodes, model.TVCatalogEpisode{TVDBID: 939, Title: "Late", Number: 3,
			AirDate: new(past.Format("2006-01-02"))})
		mustRefresh(t, db, input)
		episode := tvEpisode(t, db, 939)
		slot := c.ItemSlot.Query().Where(itemslot.ItemIDEQ(episode.ID)).OnlyX(ctx)
		if !slot.Monitored || !slot.SearchHold {
			t.Fatalf("late follow slot = %+v", slot)
		}
		if c.SearchIntent.Query().ExistX(ctx) {
			t.Fatal("late episode queued a search")
		}
		if c.ItemSlot.Query().CountX(ctx) != 1 {
			t.Fatal("the renumbered episode was treated as a late member")
		}
		if c.Event.Query().Where(event.TypeEQ("late_members.appeared")).CountX(ctx) != 1 {
			t.Fatal("missing late-member event")
		}
	})
}

func TestTVStubCompletionExpandsFollowWithoutLateHold(t *testing.T) {
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		input := ingestFixture()
		now := time.Now().UTC()
		var id int64
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			var err error
			id, _, err = metadatarepo.EnsureAuthorityStub(ctx, tx, "tv", "tvdb", "series", "900", input.Title, now)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		c := db.Catalog
		c.RootFolder.Create().SetID("stub-tv").SetPath(t.TempDir()).SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).ExecX(ctx)
		c.SlotDefinition.Create().SetID("stub-tv").SetName("HD").SetMediaKind(slotdefinition.MediaKindTv).
			SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("HD").ExecX(ctx)
		show := c.Title.Create().SetEntityID(id).SetKind("series").SetMediaKind("tv").SetSeriesType("standard").SaveX(ctx)
		c.TitleSlot.Create().SetTitleID(show.ID).SetRootFolderID("stub-tv").SetSlotDefinitionID("stub-tv").
			SetPath("Paper Lighthouse").SetQualityProfileID(1).SetMonitored(true).ExecX(ctx)
		c.Follow.Create().SetEntityID(id).SetSlotDefinitionID("stub-tv").SetAdmission("all").SetMonitor("all").SetSearchOnAdd(true).ExecX(ctx)
		if got := mustIngest(t, db, input, true); got.ID != id {
			t.Fatalf("stub was replaced: %d, want %d", got.ID, id)
		}
		if c.ItemSlot.Query().CountX(ctx) != 3 || c.ItemSlot.Query().Where(itemslot.SearchHoldEQ(true)).ExistX(ctx) ||
			c.SearchIntent.Query().CountX(ctx) != 2 || c.Event.Query().Where(event.TypeEQ("late_members.appeared")).ExistX(ctx) {
			t.Fatal("first expansion should admit old episodes and queue the two that have aired")
		}
	})
}
