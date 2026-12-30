package catalog

import (
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

func TestEnsureTVFollow(t *testing.T) {
	eachTVEngine(t, func(t *testing.T, db *store.Store) {
		ctx := t.Context()
		c := db.Catalog
		series := mustIngest(t, db, ingestFixture(), true)
		special := c.Entity.Query().Where(entity.ParentIDEQ(series.ID), entity.NumberEQ(0)).OnlyX(ctx)
		artist := c.Entity.Create().SetKind("artist").SetTitle("Artist").SetCleanTitle("artist").SetSortTitle("artist").SaveX(ctx)
		for _, kind := range []string{"tv", "movie"} {
			c.SlotDefinition.Create().SetID(kind).SetMediaKind(slotdefinition.MediaKind(kind)).SetName("HD").SetQualityFamily("video").SetScoreDomain(kind).SetDiscriminator("HD").SaveX(ctx)
		}
		policy := TVFollowPolicy{Admission: "all", Monitor: "all", SearchOnAdd: true}
		abort := errors.New("rollback")
		err := db.Transact(ctx, func(tx *store.Tx) error {
			first, created, err := EnsureTVFollow(ctx, tx, series.ID, "tv", policy, false)
			if err != nil || !created {
				t.Fatalf("create: %v, %v", created, err)
			}
			again, created, err := EnsureTVFollow(ctx, tx, series.ID, "tv", policy, false)
			if err != nil || created || again.ID != first.ID || !again.UpdatedAt.Equal(first.UpdatedAt) {
				t.Fatalf("reuse: %+v, %v", again, err)
			}
			return abort
		})
		if !errors.Is(err, abort) || c.Follow.Query().CountX(ctx) != 0 {
			t.Fatal("follow escaped rollback", err)
		}
		type result struct {
			id      int64
			created bool
			err     error
		}
		results := make(chan result, 2)
		start := make(chan struct{})
		for range 2 {
			go func() {
				<-start
				var r result
				r.err = db.Transact(ctx, func(tx *store.Tx) error {
					row, created, err := EnsureTVFollow(ctx, tx, series.ID, "tv", policy, false)
					if err == nil {
						r.id, r.created = row.ID, created
					}
					return err
				})
				results <- r
			}()
		}
		close(start)
		a, b := <-results, <-results
		if a.err != nil || b.err != nil || a.id != b.id || a.created == b.created {
			t.Fatalf("concurrent ensure: %+v, %+v", a, b)
		}
		err = c.Follow.Create().SetEntityID(series.ID).SetSlotDefinitionID("tv").SetAdmission("all").SetMonitor("all").SetSearchOnAdd(true).Exec(ctx)
		if !ent.IsConstraintError(err) {
			t.Fatalf("duplicate pair: %v", err)
		}

		ensure := func(id int64, slot string, p TVFollowPolicy, specials bool) error {
			return db.Transact(ctx, func(tx *store.Tx) error {
				_, _, err := EnsureTVFollow(ctx, tx, id, slot, p, specials)
				return err
			})
		}
		changed := policy
		changed.SearchOnAdd = false
		if err := ensure(series.ID, "tv", changed, false); !errors.Is(err, catalogrow.ErrTVFollowConflict) {
			t.Fatalf("existing policy: %v", err)
		}
		if !c.Follow.GetX(ctx, a.id).SearchOnAdd {
			t.Fatal("existing follow changed")
		}
		for _, test := range []struct {
			id   int64
			slot string
			want error
		}{
			{special.ID, "tv", ErrTVFollowSpecials}, {artist.ID, "tv", ErrTVFollowTarget}, {series.ID, "movie", ErrTVFollowTarget}, {series.ID, "absent", ErrTVFollowTarget},
		} {
			if err := ensure(test.id, test.slot, policy, false); !errors.Is(err, test.want) {
				t.Fatalf("target %d, slot %s: %v", test.id, test.slot, err)
			}
		}
		if err := ensure(special.ID, "tv", TVFollowPolicy{}, true); err == nil {
			t.Fatal("accepted missing policy")
		}
		if err := ensure(special.ID, "tv", policy, true); err != nil {
			t.Fatal(err)
		}
		c.SlotDefinition.Create().SetID("tv-uhd").SetMediaKind("tv").SetName("UHD").SetQualityFamily("video").SetScoreDomain("tv").SetDiscriminator("UHD").SaveX(ctx)
		if err := ensure(special.ID, "tv-uhd", TVFollowPolicy{Admission: "all", Monitor: "none", SearchOnAdd: false}, false); err != nil {
			t.Fatal(err)
		}
		regular := c.Entity.Query().Where(entity.ParentIDEQ(series.ID), entity.NumberEQ(1)).OnlyX(ctx)
		if err := ensure(regular.ID, "tv", TVFollowPolicy{Admission: "all", Monitor: "none", SearchOnAdd: false}, false); err != nil {
			t.Fatal(err)
		}
		if c.Follow.Query().CountX(ctx) != 4 || c.ItemSlot.Query().CountX(ctx) != 0 || c.TVSearch.Query().CountX(ctx) != 0 {
			t.Fatal("unexpected Follow or library effects")
		}
	})
}
