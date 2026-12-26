package store

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/library"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/store/ent/userrequest"
)

type intentFixture struct {
	store          *Store
	movieSlot      string
	tvSlot         string
	movie, movie2  *ent.Item
	series, season *ent.Entity
}

func newIntentFixture(t *testing.T, config DatabaseConfig) intentFixture {
	t.Helper()
	ctx := t.Context()
	s := openConformanceStoreConfig(t, ctx, t.TempDir(), nil, config)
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

func (f intentFixture) tx(t *testing.T, work func(*Tx) error) {
	t.Helper()
	if err := f.store.Transact(t.Context(), work); err != nil {
		t.Fatal(err)
	}
}

func TestEnsureIntentManualIsIdempotent(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		f := newIntentFixture(t, config)
		owner := f.store.Catalog.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(f.movie.ID).SaveX(ctx)
		var first *ent.Intent
		f.tx(t, func(tx *Tx) error {
			row, created, err := tx.EnsureIntent(ctx, IntentInput{Origin: library.OriginManual, ItemID: f.movie.ID, SlotDefinitionID: f.movieSlot})
			if err != nil || !created {
				t.Fatalf("first = %v %v", created, err)
			}
			first = row
			// The add path places the Title afterwards: the same intent gains it.
			again, err := tx.EnsureTitleIntent(ctx, owner, library.OriginManual, f.movieSlot, "")
			if err != nil || again.ID != row.ID || again.TitleID == nil || *again.TitleID != owner.ID {
				t.Fatalf("again = %+v %v", again, err)
			}
			return nil
		})
		if first.Status != intent.StatusApproved || first.TargetKey != "i:"+itoa(f.movie.ID) || first.DecidedAt == nil || first.FulfilledAt != nil {
			t.Errorf("manual intent = %+v", first)
		}
		// Another origin is another reason.
		f.tx(t, func(tx *Tx) error {
			_, created, err := tx.EnsureIntent(ctx, IntentInput{Origin: library.OriginDiskImport, ItemID: f.movie.ID, SlotDefinitionID: f.movieSlot, TitleID: owner.ID})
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
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		f := newIntentFixture(t, config)
		owner := f.store.Catalog.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(f.movie.ID).SaveX(ctx)
		for name, in := range map[string]IntentInput{
			"request":     {Origin: library.OriginUserRequest, ItemID: f.movie.ID, SlotDefinitionID: f.movieSlot},
			"no target":   {Origin: library.OriginManual, SlotDefinitionID: f.movieSlot},
			"two targets": {Origin: library.OriginManual, ItemID: f.movie.ID, EntityID: f.series.ID, SlotDefinitionID: f.movieSlot},
			"no slot":     {Origin: library.OriginManual, ItemID: f.movie.ID},
			"list no ref": {Origin: library.OriginImportList, ItemID: f.movie.ID, SlotDefinitionID: f.movieSlot, ImportListID: 1},
			"manual ref":  {Origin: library.OriginManual, ItemID: f.movie.ID, SlotDefinitionID: f.movieSlot, ListEntryRef: "tmdb:movie:1"},
			"kind":        {Origin: library.OriginManual, ItemID: f.movie.ID, SlotDefinitionID: f.tvSlot, TitleID: owner.ID},
			"scope":       {Origin: library.OriginManual, EntityID: f.series.ID, SlotDefinitionID: f.tvSlot, ScopeEntityIDs: []int64{f.series.ID}},
		} {
			err := f.store.Transact(ctx, func(tx *Tx) error {
				_, _, err := tx.EnsureIntent(ctx, in)
				return err
			})
			if err == nil {
				t.Errorf("%s accepted", name)
			}
		}
		// The CHECK constraint keeps user_request intents in user_requests.
		_, err := f.store.Catalog.Intent.Create().SetOrigin(intent.OriginUserRequest).SetStatus(intent.StatusPending).
			SetTargetKey("i:1").SetItemID(f.movie.ID).SetSlotDefinitionID(f.movieSlot).Save(ctx)
		if err == nil {
			t.Error("user_request intent stored in intents")
		}
	})
}

func TestIntentTransitions(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		f := newIntentFixture(t, config)
		now := time.Now()
		var row *ent.Intent
		f.tx(t, func(tx *Tx) error {
			var err error
			list := tx.Catalog.ImportList.Create().SetName("pending list").SetProvider("custom_json").SetMediaKind("movie").
				SetSlotTemplates(nil).SetApproval("manual").SaveX(ctx)
			row, _, err = tx.EnsureIntent(ctx, IntentInput{Origin: library.OriginImportList, ItemID: f.movie.ID, SlotDefinitionID: f.movieSlot,
				ImportListID: list.ID, ListEntryRef: "tmdb:movie:1", ManualApproval: true})
			return err
		})
		if row.Status != intent.StatusPending || row.DecidedAt != nil {
			t.Fatalf("pending list intent = %+v", row)
		}
		f.tx(t, func(tx *Tx) error {
			if err := tx.TransitionIntent(ctx, row.ID, library.StatusApproved, library.StatusWithdrawn, "", "", now); !errors.Is(err, ErrIntentStateConflict) {
				t.Errorf("stale from = %v", err)
			}
			if err := tx.TransitionIntent(ctx, row.ID, library.StatusDeclined, library.StatusApproved, "alice", "", now); !errors.Is(err, library.ErrTransition) {
				t.Errorf("declined → approved = %v", err)
			}
			if err := tx.TransitionIntent(ctx, row.ID, library.StatusPending, library.StatusApproved, "alice", "no", now); err == nil {
				t.Error("approval with a reason")
			}
			return tx.TransitionIntent(ctx, row.ID, library.StatusPending, library.StatusDeclined, "alice", "not this one", now)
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
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		f := newIntentFixture(t, config)
		list := f.store.Catalog.ImportList.Create().SetName("list").SetProvider("custom_json").SetMediaKind("movie").SetSlotTemplates(nil).SaveX(ctx)
		ensure := func(target int64) (*ent.Intent, bool) {
			t.Helper()
			var row *ent.Intent
			var created bool
			f.tx(t, func(tx *Tx) error {
				var err error
				row, created, err = tx.EnsureIntent(ctx, IntentInput{Origin: library.OriginImportList, ItemID: target, SlotDefinitionID: f.movieSlot,
					ImportListID: list.ID, ListEntryRef: "tmdb:movie:" + itoa(target)})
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
		f.tx(t, func(tx *Tx) error {
			return tx.TransitionIntent(ctx, first.ID, library.StatusApproved, library.StatusWithdrawn, "", "", time.Now())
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
		f.tx(t, func(tx *Tx) error {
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
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		f := newIntentFixture(t, config)
		c := f.store.Catalog
		movieTitle := c.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(f.movie.ID).SaveX(ctx)
		orphan := c.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(f.movie2.ID).SaveX(ctx)
		seriesTitle := c.Title.Create().SetKind(title.KindSeries).SetMediaKind(title.MediaKindTv).SetSeriesType(title.SeriesTypeStandard).
			SetEntityID(f.series.ID).SaveX(ctx)
		var manual *ent.Intent
		f.tx(t, func(tx *Tx) error {
			var err error
			manual, err = tx.EnsureTitleIntent(ctx, movieTitle, library.OriginManual, "", "")
			return err
		})
		if manual.SlotDefinitionID == "" {
			t.Fatal("default slot not chosen")
		}
		// A season request keeps the series Title.
		c.UserRequest.Create().SetRequestedBy("alice").SetSlotID(f.tvSlot).SetEntityID(f.season.ID).SetIncludeSpecials(false).
			SetQuotaUnits(1).SetStatus(userrequest.StatusPending).ExecX(ctx)
		ids, err := f.store.TitlesWithoutActiveIntent(ctx)
		if err != nil || !slices.Equal(ids, []int64{orphan.ID}) {
			t.Fatalf("no active intent = %v %v (want %d)", ids, err, orphan.ID)
		}
		f.tx(t, func(tx *Tx) error {
			return tx.TransitionIntent(ctx, manual.ID, library.StatusApproved, library.StatusWithdrawn, "", "", time.Now())
		})
		c.UserRequest.Update().SetStatus(userrequest.StatusDeclined).SetDecidedBy("alice").SetDecidedAt(time.Now()).ExecX(ctx)
		ids, err = f.store.TitlesWithoutActiveIntent(ctx)
		if err != nil || !slices.Equal(ids, []int64{movieTitle.ID, orphan.ID, seriesTitle.ID}) {
			t.Fatalf("after withdrawal = %v %v", ids, err)
		}
		f.tx(t, func(tx *Tx) error {
			got, err := tx.TitleIntents(ctx, movieTitle)
			if err != nil || len(got) != 1 || got[0].ID != manual.ID {
				t.Errorf("title intents = %v %v", got, err)
			}
			return nil
		})
	})
}
