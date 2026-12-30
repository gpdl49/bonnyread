package repo

import (
	"errors"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/library"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/exclusion"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/importlist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

type listFixture struct {
	intentFixture
	root    string
	profile int64
	episode *ent.Item
}

func newListFixture(t *testing.T, config store.DatabaseConfig) listFixture {
	t.Helper()
	ctx := t.Context()
	f := listFixture{intentFixture: newIntentFixture(t, config), root: "list-movies"}
	c := f.store.Catalog
	c.RootFolder.Create().SetID(f.root).SetPath("/fixtures/list-movies").SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindMovie).ExecX(ctx)
	c.RootFolder.Create().SetID("list-tv").SetPath("/fixtures/list-tv").SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).ExecX(ctx)
	f.profile = c.QualityProfile.Create().SetName("List Movies").SetMediaKind(qualityprofile.MediaKindMovie).
		SetItems([]model.QualityProfileItem{}).SetCutoff("fixture").SaveX(ctx).ID
	c.ExternalID.Create().SetItemID(f.movie.ID).SetProvider("tmdb").SetNamespace("movie").SetValue("1").ExecX(ctx)
	c.ExternalID.Create().SetItemID(f.movie2.ID).SetProvider("tmdb").SetNamespace("movie").SetValue("2").ExecX(ctx)
	c.ExternalID.Create().SetEntityID(f.series.ID).SetProvider("tvdb").SetNamespace("series").SetValue("100").ExecX(ctx)
	f.episode = c.Item.Create().SetKind(item.KindEpisode).SetTitle("Pilot").SetCleanTitle("pilot").SetSortKey(1).
		SetContainerID(f.season.ID).SaveX(ctx)
	return f
}

func (f listFixture) list(t *testing.T, in ImportListInput) *ent.ImportList {
	t.Helper()
	var row *ent.ImportList
	f.tx(t, func(tx *store.Tx) (err error) {
		row, err = CreateImportList(t.Context(), tx, in)
		return err
	})
	return row
}

func movieList(name string, f listFixture) ImportListInput {
	return ImportListInput{Name: name, Provider: "custom_json", MediaKind: "movie", Enabled: true,
		Settings:      map[string]any{"url": "https://lists.invalid/" + name + ".json"},
		SlotTemplates: []model.ImportListSlotTemplate{{SlotDefinitionID: f.movieSlot}}}
}

// placeMovie gives a movie a Title, TitleSlot and monitored ItemSlot.
func (f listFixture) placeMovie(t *testing.T, m *ent.Item) (*ent.Title, *ent.ItemSlot) {
	t.Helper()
	ctx := t.Context()
	c := f.store.Catalog
	owner := c.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(m.ID).SaveX(ctx)
	ts := c.TitleSlot.Create().SetTitleID(owner.ID).SetSlotDefinitionID(f.movieSlot).SetRootFolderID(f.root).
		SetPath(m.Title).SetQualityProfileID(f.profile).SaveX(ctx)
	slot := c.ItemSlot.Create().SetItemID(m.ID).SetTitleSlotID(ts.ID).SetSlotDefinitionID(f.movieSlot).SetMonitored(true).SaveX(ctx)
	return owner, slot
}

func TestImportListValidation(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := newListFixture(t, config)
		good := movieList("good", f)
		for name, mutate := range map[string]func(*ImportListInput){
			"name":         func(in *ImportListInput) { in.Name = " " },
			"provider":     func(in *ImportListInput) { in.Provider = "made_up" },
			"unavailable":  func(in *ImportListInput) { in.Provider = "trakt" },
			"kind":         func(in *ImportListInput) { in.MediaKind = "music" },
			"settings":     func(in *ImportListInput) { in.Settings = map[string]any{"url": "file:///etc/passwd"} },
			"interval":     func(in *ImportListInput) { in.SyncIntervalS = 60 },
			"no templates": func(in *ImportListInput) { in.SlotTemplates = nil },
			"slot kind": func(in *ImportListInput) {
				in.SlotTemplates = []model.ImportListSlotTemplate{{SlotDefinitionID: f.tvSlot}}
			},
			"duplicate slot": func(in *ImportListInput) { in.SlotTemplates = append(in.SlotTemplates, in.SlotTemplates[0]) },
			"root kind": func(in *ImportListInput) {
				root := "list-tv"
				in.SlotTemplates = []model.ImportListSlotTemplate{{SlotDefinitionID: f.movieSlot, RootFolderID: &root}}
			},
			"delete files": func(in *ImportListInput) { in.Retraction = importlist.RetractionRemoveDeleteFiles },
			"owner":        func(in *ImportListInput) { in.OwnerID = "alice" },
		} {
			in := good
			in.SlotTemplates = append([]model.ImportListSlotTemplate(nil), good.SlotTemplates...)
			mutate(&in)
			err := f.store.Transact(ctx, func(tx *store.Tx) error { _, err := CreateImportList(ctx, tx, in); return err })
			if !errors.Is(err, ErrImportListInvalid) {
				t.Errorf("%s: %v", name, err)
			}
		}
		good.Tags = []string{"Lists", "lists", " ", "4K"}
		row := f.list(t, good)
		if row.Preset != importlist.PresetAll || row.Approval != importlist.ApprovalAuto || row.Retraction != importlist.RetractionNone ||
			row.SyncIntervalS != 86400 || len(row.Tags) != 2 {
			t.Errorf("defaults = %+v", row)
		}
		changed := good
		changed.Provider = "trakt"
		if err := f.store.Transact(ctx, func(tx *store.Tx) error { _, err := UpdateImportList(ctx, tx, row.ID, changed); return err }); !errors.Is(err, ErrImportListInvalid) {
			t.Errorf("provider change = %v", err)
		}
		changed = good
		changed.Retraction = importlist.RetractionUnmonitor
		f.tx(t, func(tx *store.Tx) error { _, err := UpdateImportList(ctx, tx, row.ID, changed); return err })
		if got := f.store.Catalog.ImportList.GetX(ctx, row.ID); got.Retraction != importlist.RetractionUnmonitor {
			t.Errorf("update = %+v", got)
		}
	})
}

// Entries resolve to catalog nodes by external id and become one intent per
// slot template; unknown and excluded entries are counted, not added
// (DOM-069, DOM-097, Flow 4.6).
func TestApplyImportListEntries(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := newListFixture(t, config)
		manual := f.list(t, func() ImportListInput {
			in := movieList("manual", f)
			in.Approval = importlist.ApprovalManual
			return in
		}())
		auto := f.list(t, movieList("auto", f))
		owned, _ := f.placeMovie(t, f.movie)
		f.tx(t, func(tx *store.Tx) error {
			_, err := CreateExclusion(ctx, tx, ExclusionInput{Ref: &library.ExternalRef{Provider: "tmdb", Namespace: "movie", Value: "2"},
				AppliesTo: exclusion.AppliesToAutoAdds})
			return err
		})
		entries := []library.ListEntry{
			{Ref: library.ExternalRef{Provider: "tmdb", Namespace: "movie", Value: "1"}},
			{Ref: library.ExternalRef{Provider: "tmdb", Namespace: "movie", Value: "2"}},
			{Ref: library.ExternalRef{Provider: "tmdb", Namespace: "movie", Value: "999"}},
		}
		apply := func(list *ent.ImportList) (ListSyncCounts, []*ent.Intent) {
			t.Helper()
			var counts ListSyncCounts
			var pending []*ent.Intent
			f.tx(t, func(tx *store.Tx) (err error) {
				counts, pending, err = ApplyImportListEntries(ctx, tx, list, entries, time.Now())
				return err
			})
			return counts, pending
		}
		counts, pending := apply(manual)
		if counts != (ListSyncCounts{Entries: 3, Intents: 2, Excluded: 1}) || len(pending) != 0 {
			t.Fatalf("manual list = %+v %v", counts, pending)
		}
		row := f.store.Catalog.Intent.Query().Where(intent.ImportListIDEQ(manual.ID), intent.ListEntryRefEQ("tmdb:movie:1")).OnlyX(ctx)
		if row.Status != intent.StatusPending || row.TitleID == nil || *row.TitleID != owned.ID || *row.ListEntryRef != "tmdb:movie:1" ||
			row.Preset == nil || *row.Preset != intent.PresetAll {
			t.Errorf("manual list intent = %+v", row)
		}
		stub := f.store.Catalog.Intent.Query().Where(intent.ImportListIDEQ(manual.ID), intent.ListEntryRefEQ("tmdb:movie:999")).OnlyX(ctx)
		if stub.Status != intent.StatusPending || stub.TitleID != nil || f.store.Catalog.Item.GetX(ctx, *stub.ItemID).CatalogState != item.CatalogStateStub {
			t.Fatalf("unresolved movie stub intent = %+v", stub)
		}
		counts, pending = apply(auto)
		if counts.Intents != 2 || len(pending) != 2 {
			t.Fatalf("auto list = %+v %+v", counts, pending)
		}
		for _, in := range pending {
			if in.Status != intent.StatusApproved {
				t.Fatalf("auto list intent = %+v", in)
			}
			if *in.ItemID == f.movie.ID {
				f.tx(t, func(tx *store.Tx) error { return MarkIntentFulfilled(ctx, tx, in.ID, owned.ID, time.Now()) })
			} else if *in.ItemID != *stub.ItemID {
				t.Fatalf("ref %s did not reuse its stub", *in.ListEntryRef)
			}
		}
		if _, pending = apply(auto); len(pending) != 1 || *pending[0].ItemID != *stub.ItemID {
			t.Errorf("only the stub should remain pending: %+v", pending)
		}
		// An entity exclusion on the series blocks its episodes too, and a
		// manual add is never blocked (only auto_adds/both are checked).
		f.tx(t, func(tx *store.Tx) error {
			if _, err := CreateExclusion(ctx, tx, ExclusionInput{EntityID: f.series.ID, AppliesTo: exclusion.AppliesToBoth}); err != nil {
				return err
			}
			for _, tc := range []struct {
				entity, item int64
				purpose      library.AppliesTo
				want         bool
			}{
				{0, f.episode.ID, library.AppliesToAutoAdds, true},
				{f.season.ID, 0, library.AppliesToUserRequests, true},
				{0, f.movie.ID, library.AppliesToAutoAdds, false},
				{0, f.movie2.ID, library.AppliesToAutoAdds, true},
				{0, f.movie2.ID, library.AppliesToUserRequests, false},
			} {
				got, err := Excluded(ctx, tx, tc.entity, tc.item, nil, tc.purpose)
				if err != nil || got != tc.want {
					t.Errorf("excluded(%+v) = %v %v", tc, got, err)
				}
			}
			if _, err := CreateExclusion(ctx, tx, ExclusionInput{EntityID: f.series.ID, AppliesTo: exclusion.AppliesToBoth}); !errors.Is(err, ErrExclusionExists) {
				t.Errorf("duplicate exclusion = %v", err)
			}
			if _, err := CreateExclusion(ctx, tx, ExclusionInput{EntityID: f.series.ID, ItemID: f.movie.ID, AppliesTo: exclusion.AppliesToBoth}); !errors.Is(err, ErrExclusionInvalid) {
				t.Errorf("two keys = %v", err)
			}
			if _, err := CreateExclusion(ctx, tx, ExclusionInput{Ref: &library.ExternalRef{Provider: "nope", Namespace: "x", Value: "1"}, AppliesTo: exclusion.AppliesToBoth}); !errors.Is(err, ErrExclusionInvalid) {
				t.Errorf("unknown provider = %v", err)
			}
			return nil
		})
	})
}

// Retraction withdraws vanished entries and applies the list policy only to
// Titles left without an active or manual intent (DOM-094, OPN-040).
func TestRetractImportLists(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := newListFixture(t, config)
		c := f.store.Catalog
		unmonitor := f.list(t, func() ImportListInput {
			in := movieList("unmonitor", f)
			in.Retraction = importlist.RetractionUnmonitor
			return in
		}())
		remove := f.list(t, func() ImportListInput {
			in := movieList("remove", f)
			in.Retraction = importlist.RetractionRemoveKeepFiles
			return in
		}())
		first, firstSlot := f.placeMovie(t, f.movie)
		second, _ := f.placeMovie(t, f.movie2)
		file := c.CatalogFile.Create().SetRootFolderID(f.root).SetPath("two/two.mkv").SetSizeBytes(1).SetTitleSlotID(
			c.TitleSlot.Query().Where(titleslot.TitleIDEQ(second.ID)).OnlyIDX(ctx)).SaveX(ctx)
		one := library.ListEntry{Ref: library.ExternalRef{Provider: "tmdb", Namespace: "movie", Value: "1"}}
		two := library.ListEntry{Ref: library.ExternalRef{Provider: "tmdb", Namespace: "movie", Value: "2"}}
		f.tx(t, func(tx *store.Tx) error {
			for list, entries := range map[*ent.ImportList][]library.ListEntry{unmonitor: {one}, remove: {two}} {
				if _, _, err := ApplyImportListEntries(ctx, tx, list, entries, time.Now()); err != nil {
					return err
				}
			}
			return nil
		})
		// Both entries still present: nothing happens.
		retract := func(present map[int64]map[string]bool) []RetractionOutcome {
			t.Helper()
			var out []RetractionOutcome
			f.tx(t, func(tx *store.Tx) (err error) {
				out, err = RetractImportLists(ctx, tx, present, time.Now())
				return err
			})
			return out
		}
		if out := retract(map[int64]map[string]bool{unmonitor.ID: {"tmdb:movie:1": true}, remove.ID: {"tmdb:movie:2": true}}); len(out) != 0 {
			t.Fatalf("no change = %+v", out)
		}
		// The first movie also has a manual intent: it is never affected.
		f.tx(t, func(tx *store.Tx) error {
			_, err := catalogrow.EnsureTitleIntent(ctx, tx.Catalog, first, model.OriginManual, f.movieSlot, "")
			return err
		})
		out := retract(map[int64]map[string]bool{unmonitor.ID: {}, remove.ID: {}})
		if len(out) != 2 || out[0].TitleID != first.ID || out[0].Effect != library.RetractionNone ||
			out[1].TitleID != second.ID || out[1].Effect != library.RetractionRemoveKeepFiles {
			t.Fatalf("retraction = %+v", out)
		}
		if !c.ItemSlot.GetX(ctx, firstSlot.ID).Monitored {
			t.Error("manually added movie unmonitored")
		}
		if c.Title.Query().Where(title.IDEQ(second.ID)).ExistX(ctx) {
			t.Error("removed title still exists")
		}
		kept := c.CatalogFile.GetX(ctx, file.ID)
		if kept.TitleSlotID != nil || c.CatalogFileLink.Query().CountX(ctx) != 0 {
			t.Errorf("file not unmapped: %+v", kept)
		}
		if n := c.Intent.Query().Where(intent.ImportListIDEQ(unmonitor.ID), intent.StatusEQ(intent.StatusWithdrawn)).CountX(ctx); n != 1 {
			t.Errorf("withdrawn unmonitor-list intents = %d", n)
		}
		// Without the manual intent, unmonitor applies; re-appearing
		// re-activates the withdrawn intent.
		c.Intent.Delete().Where(intent.OriginEQ(intent.OriginManual)).ExecX(ctx)
		f.tx(t, func(tx *store.Tx) error {
			_, _, err := ApplyImportListEntries(ctx, tx, unmonitor, []library.ListEntry{one}, time.Now())
			return err
		})
		if n := c.Intent.Query().Where(intent.ImportListIDEQ(unmonitor.ID)).CountX(ctx); n != 1 {
			t.Fatalf("re-activation created a row: %d", n)
		}
		out = retract(map[int64]map[string]bool{unmonitor.ID: {}, remove.ID: {}})
		if len(out) != 1 || out[0].Effect != library.RetractionUnmonitor {
			t.Fatalf("unmonitor retraction = %+v", out)
		}
		slot := c.ItemSlot.GetX(ctx, firstSlot.ID)
		if slot.Monitored || slot.Version != firstSlot.Version+1 {
			t.Errorf("item slot = %+v", slot)
		}
	})
}

// Removing a Title keeps its files unmapped, withdraws its requests, deletes
// its follows and intents and can add an exclusion (DOM-055); download
// history blocks removal.
func TestRemoveTitle(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		f := newListFixture(t, config)
		c := f.store.Catalog
		owner, slot := f.placeMovie(t, f.movie)
		f.tx(t, func(tx *store.Tx) error {
			_, err := catalogrow.EnsureTitleIntent(ctx, tx.Catalog, owner, model.OriginManual, f.movieSlot, "")
			return err
		})
		request := c.Intent.Create().SetOrigin(intent.OriginUserRequest).SetRequestedBy("alice").SetSlotDefinitionID(f.movieSlot).
			SetItemID(f.movie.ID).SetTargetKey(model.ItemTargetKey(f.movie.ID)).SetQuotaUnits(1).SetStatus(intent.StatusPending).SaveX(ctx)
		remove := func(opts RemoveTitleOptions) error {
			return f.store.Transact(ctx, func(tx *store.Tx) error { return RemoveTitle(ctx, tx, owner.ID, opts) })
		}
		if err := remove(RemoveTitleOptions{}); !errors.Is(err, ErrFileDeletionUnsupported) {
			t.Fatalf("delete files = %v", err)
		}
		if err := remove(RemoveTitleOptions{KeepFiles: true}); err == nil {
			t.Fatal("request withdrawn without an actor")
		}
		_, err := f.store.State.DB.ExecContext(ctx, store.Bind(config.IsPostgres(), `INSERT INTO downloads (id,release_title,release_id,nzb_url,phase) VALUES ('d1','One','r1','https://indexer.invalid/1','downloading')`))
		if err == nil {
			c.DownloadTarget.Create().SetDownloadID("d1").SetItemID(f.movie.ID).SetSlotDefinitionID(f.movieSlot).SetItemSlotID(slot.ID).SaveX(ctx)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := remove(RemoveTitleOptions{KeepFiles: true, Actor: "alice"}); !errors.Is(err, ErrTitleInUse) {
			t.Fatalf("in use = %v", err)
		}
		if _, err := f.store.State.DB.ExecContext(ctx, "DELETE FROM download_targets; DELETE FROM downloads"); err != nil {
			t.Fatal(err)
		}
		if err := remove(RemoveTitleOptions{KeepFiles: true, Exclude: true, Actor: "alice", Now: time.Now()}); err != nil {
			t.Fatal(err)
		}
		if c.Title.Query().ExistX(ctx) || c.TitleSlot.Query().ExistX(ctx) || c.ItemSlot.Query().Where(itemslot.IDEQ(slot.ID)).ExistX(ctx) ||
			c.Intent.Query().Where(intent.OriginNEQ(intent.OriginUserRequest)).ExistX(ctx) {
			t.Error("library rows survived removal")
		}
		if got := c.Intent.GetX(ctx, request.ID); got.Status != intent.StatusWithdrawn || got.WithdrawnBy == nil || got.WithdrawnAt == nil {
			t.Errorf("request = %+v", got)
		}
		ex := c.Exclusion.Query().OnlyX(ctx)
		if ex.ItemID == nil || *ex.ItemID != f.movie.ID || ex.AppliesTo != exclusion.AppliesToBoth || ex.Reason != exclusion.ReasonRemovedWithExclusion {
			t.Errorf("exclusion = %+v", ex)
		}
	})
}
