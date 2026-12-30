package repo

import (
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

type intentFixture struct {
	store          *store.Store
	movieSlot      string
	tvSlot         string
	movie, movie2  *ent.Item
	series, season *ent.Entity
}

func newIntentFixture(t *testing.T, config store.DatabaseConfig) intentFixture {
	t.Helper()
	ctx := t.Context()
	s, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	c := s.Catalog
	c.User.Create().SetID("alice").SetKind("human").SetUsername("alice").SetUsernameFolded("alice").SetRole("requester").ExecX(ctx)
	c.SlotDefinition.Create().SetID("intent-movie").SetName("Intent HD").SetMediaKind("movie").SetQualityFamily("video").
		SetScoreDomain("movie").SetDiscriminator("ihd").ExecX(ctx)
	c.SlotDefinition.Create().SetID("intent-tv").SetName("Intent TV").SetMediaKind("tv").SetQualityFamily("video").
		SetScoreDomain("tv").SetDiscriminator("itv").ExecX(ctx)
	newMovie := func(name string) *ent.Item {
		return c.Item.Create().SetKind(item.KindMovie).SetTitle(name).SetCleanTitle(name).SetSortKey(0).SaveX(ctx)
	}
	series := c.Entity.Create().SetKind(entity.KindSeries).SetTitle("Invented").SetSortTitle("invented").SetCleanTitle("invented").SaveX(ctx)
	season := c.Entity.Create().SetKind(entity.KindSeason).SetTitle("Season 1").SetSortTitle("season 1").SetCleanTitle("season 1").
		SetNumber(1).SetParentID(series.ID).SaveX(ctx)
	return intentFixture{store: s, movieSlot: "intent-movie", tvSlot: "intent-tv", movie: newMovie("one"), movie2: newMovie("two"),
		series: series, season: season}
}

func (f intentFixture) tx(t *testing.T, work func(*store.Tx) error) {
	t.Helper()
	if err := f.store.Transact(t.Context(), work); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureIntentManualIsIdempotent(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := newIntentFixture(t, config)
		owner := f.store.Catalog.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(f.movie.ID).SaveX(ctx)
		var first *ent.Intent
		f.tx(t, func(tx *store.Tx) error {
			row, created, err := catalogrow.EnsureIntent(ctx, tx.Catalog, catalogrow.IntentInput{Origin: model.OriginManual, ItemID: f.movie.ID, SlotDefinitionID: f.movieSlot})
			if err != nil || !created {
				t.Fatalf("first = %v %v", created, err)
			}
			first = row
			// The add path places the Title afterwards: the same intent gains it.
			again, err := catalogrow.EnsureTitleIntent(ctx, tx.Catalog, owner, model.OriginManual, f.movieSlot, "")
			if err != nil || again.ID != row.ID || again.TitleID == nil || *again.TitleID != owner.ID {
				t.Fatalf("again = %+v %v", again, err)
			}
			return nil
		})
		if first.Status != intent.StatusApproved || first.TargetKey != "i:"+strconv.FormatInt(f.movie.ID, 10) || first.DecidedAt == nil || first.FulfilledAt != nil {
			t.Errorf("manual intent = %+v", first)
		}
		// Another origin is another reason.
		f.tx(t, func(tx *store.Tx) error {
			_, created, err := catalogrow.EnsureIntent(ctx, tx.Catalog, catalogrow.IntentInput{Origin: model.OriginDiskImport, ItemID: f.movie.ID, SlotDefinitionID: f.movieSlot, TitleID: owner.ID})
			if err != nil || !created {
				t.Fatalf("disk import = %v %v", created, err)
			}
			return nil
		})
		if n := f.store.Catalog.Intent.Query().CountX(ctx); n != 2 {
			t.Errorf("intents = %d", n)
		}
	})
}

func TestEnsureIntentRejectsInvalidInput(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := newIntentFixture(t, config)
		owner := f.store.Catalog.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(f.movie.ID).SaveX(ctx)
		for name, in := range map[string]catalogrow.IntentInput{
			"request":     {Origin: model.OriginUserRequest, ItemID: f.movie.ID, SlotDefinitionID: f.movieSlot},
			"no target":   {Origin: model.OriginManual, SlotDefinitionID: f.movieSlot},
			"two targets": {Origin: model.OriginManual, ItemID: f.movie.ID, EntityID: f.series.ID, SlotDefinitionID: f.movieSlot},
			"no slot":     {Origin: model.OriginManual, ItemID: f.movie.ID},
			"list no ref": {Origin: model.OriginImportList, ItemID: f.movie.ID, SlotDefinitionID: f.movieSlot, ImportListID: 1},
			"manual ref":  {Origin: model.OriginManual, ItemID: f.movie.ID, SlotDefinitionID: f.movieSlot, ListEntryRef: "tmdb:movie:1"},
			"kind":        {Origin: model.OriginManual, ItemID: f.movie.ID, SlotDefinitionID: f.tvSlot, TitleID: owner.ID},
			"scope":       {Origin: model.OriginManual, EntityID: f.series.ID, SlotDefinitionID: f.tvSlot, ScopeEntityIDs: []int64{f.series.ID}},
		} {
			err := f.store.Transact(ctx, func(tx *store.Tx) error {
				_, _, err := catalogrow.EnsureIntent(ctx, tx.Catalog, in)
				return err
			})
			if err == nil {
				t.Errorf("%s accepted", name)
			}
		}
	})
}

func TestIntentTransitions(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := newIntentFixture(t, config)
		now := time.Now()
		var row *ent.Intent
		f.tx(t, func(tx *store.Tx) error {
			var err error
			list := tx.Catalog.ImportList.Create().SetName("pending list").SetProvider("custom_json").SetMediaKind("movie").
				SetSlotTemplates(nil).SetApproval("manual").SaveX(ctx)
			row, _, err = catalogrow.EnsureIntent(ctx, tx.Catalog, catalogrow.IntentInput{Origin: model.OriginImportList, ItemID: f.movie.ID, SlotDefinitionID: f.movieSlot,
				ImportListID: list.ID, ListEntryRef: "tmdb:movie:1", ManualApproval: true})
			return err
		})
		if row.Status != intent.StatusPending || row.DecidedAt != nil {
			t.Fatalf("pending list intent = %+v", row)
		}
		f.tx(t, func(tx *store.Tx) error {
			if err := TransitionIntent(ctx, tx, row.ID, model.StatusApproved, model.StatusWithdrawn, "", "", now); !errors.Is(err, ErrIntentStateConflict) {
				t.Errorf("stale from = %v", err)
			}
			if err := TransitionIntent(ctx, tx, row.ID, model.StatusDeclined, model.StatusApproved, "alice", "", now); !errors.Is(err, model.ErrTransition) {
				t.Errorf("declined → approved = %v", err)
			}
			if err := TransitionIntent(ctx, tx, row.ID, model.StatusPending, model.StatusApproved, "alice", "no", now); err == nil {
				t.Error("approval with a reason")
			}
			return TransitionIntent(ctx, tx, row.ID, model.StatusPending, model.StatusDeclined, "alice", "not this one", now)
		})
		got := f.store.Catalog.Intent.GetX(ctx, row.ID)
		if got.Status != intent.StatusDeclined || got.DecidedBy == nil || *got.DecidedBy != "alice" || got.DeclineReason == nil || got.DecidedAt == nil {
			t.Errorf("declined = %+v", got)
		}
	})
}

// A list entry has one intent per (list, target, slot). A re-appearing entry
// re-activates the withdrawn row; a declined one stays declined (DOM-069).
func TestListIntentReactivation(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := newIntentFixture(t, config)
		list := f.store.Catalog.ImportList.Create().SetName("list").SetProvider("custom_json").SetMediaKind("movie").SetSlotTemplates(nil).SaveX(ctx)
		ensure := func(target int64) (*ent.Intent, bool) {
			t.Helper()
			var row *ent.Intent
			var created bool
			f.tx(t, func(tx *store.Tx) error {
				var err error
				row, created, err = catalogrow.EnsureIntent(ctx, tx.Catalog, catalogrow.IntentInput{Origin: model.OriginImportList, ItemID: target, SlotDefinitionID: f.movieSlot,
					ImportListID: list.ID, ListEntryRef: "tmdb:movie:" + strconv.FormatInt(target, 10)})
				return err
			})
			return row, created
		}
		first, created := ensure(f.movie.ID)
		if !created || first.Status != intent.StatusApproved {
			t.Fatalf("first = %+v", first)
		}
		if again, created := ensure(f.movie.ID); created || again.ID != first.ID {
			t.Fatalf("again = %+v %v", again, created)
		}
		f.tx(t, func(tx *store.Tx) error {
			return TransitionIntent(ctx, tx, first.ID, model.StatusApproved, model.StatusWithdrawn, "", "", time.Now())
		})
		if w := f.store.Catalog.Intent.GetX(ctx, first.ID); w.Status != intent.StatusWithdrawn || w.WithdrawnAt == nil {
			t.Fatalf("withdrawn = %+v", w)
		}
		back, created := ensure(f.movie.ID)
		if created || back.ID != first.ID || back.Status != intent.StatusApproved || back.WithdrawnAt != nil {
			t.Fatalf("reactivated = %+v %v", back, created)
		}
		// The partial unique index enforces DOM-069 in the database too.
		_, err := f.store.Catalog.Intent.Create().SetOrigin(intent.OriginImportList).SetStatus(intent.StatusApproved).
			SetTargetKey(first.TargetKey).SetItemID(f.movie.ID).SetSlotDefinitionID(f.movieSlot).SetImportListID(list.ID).
			SetListEntryRef("dup").Save(ctx)
		if err == nil {
			t.Error("duplicate list intent stored")
		}
		second, _ := ensure(f.movie2.ID)
		f.tx(t, func(tx *store.Tx) error {
			return tx.Catalog.Intent.UpdateOneID(second.ID).SetStatus(intent.StatusDeclined).Exec(ctx)
		})
		if again, _ := ensure(f.movie2.ID); again.Status != intent.StatusDeclined {
			t.Errorf("declined entry re-activated: %+v", again)
		}
	})
}

// A Title with no pending or approved intent, here or as a user request, is
// in the "no active intent" filter (DOM-052).
func TestTitlesWithoutActiveIntent(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := newIntentFixture(t, config)
		c := f.store.Catalog
		movieTitle := c.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(f.movie.ID).SaveX(ctx)
		orphan := c.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(f.movie2.ID).SaveX(ctx)
		seriesTitle := c.Title.Create().SetKind(title.KindSeries).SetMediaKind(title.MediaKindTv).SetSeriesType(title.SeriesTypeStandard).
			SetEntityID(f.series.ID).SaveX(ctx)
		var manual *ent.Intent
		f.tx(t, func(tx *store.Tx) error {
			var err error
			manual, err = catalogrow.EnsureTitleIntent(ctx, tx.Catalog, movieTitle, model.OriginManual, "", "")
			return err
		})
		if manual.SlotDefinitionID == "" {
			t.Fatal("default slot not chosen")
		}
		// A season request keeps the series Title.
		c.Intent.Create().SetOrigin(intent.OriginUserRequest).SetRequestedBy("alice").SetSlotDefinitionID(f.tvSlot).SetEntityID(f.season.ID).SetTargetKey(model.EntityTargetKey(f.season.ID)).SetIncludeSpecials(false).
			SetQuotaUnits(1).SetStatus(intent.StatusPending).ExecX(ctx)
		ids, err := TitlesWithoutActiveIntent(ctx, f.store)
		if err != nil || !slices.Equal(ids, []int64{orphan.ID}) {
			t.Fatalf("no active intent = %v %v (want %d)", ids, err, orphan.ID)
		}
		f.tx(t, func(tx *store.Tx) error {
			return TransitionIntent(ctx, tx, manual.ID, model.StatusApproved, model.StatusWithdrawn, "", "", time.Now())
		})
		c.Intent.Update().Where(intent.OriginEQ(intent.OriginUserRequest)).SetStatus(intent.StatusDeclined).SetDecidedBy("alice").SetDecidedAt(time.Now()).ExecX(ctx)
		ids, err = TitlesWithoutActiveIntent(ctx, f.store)
		if err != nil || !slices.Equal(ids, []int64{movieTitle.ID, orphan.ID, seriesTitle.ID}) {
			t.Fatalf("after withdrawal = %v %v", ids, err)
		}
		f.tx(t, func(tx *store.Tx) error {
			got, err := TitleIntents(ctx, tx, movieTitle)
			if err != nil || len(got) != 1 || got[0].ID != manual.ID {
				t.Errorf("title intents = %v %v", got, err)
			}
			return nil
		})
	})
}

func eachTVAcquisitionEngine(t *testing.T, test func(*testing.T, store.DatabaseConfig)) {
	t.Run("sqlite", func(t *testing.T) { test(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { test(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}
