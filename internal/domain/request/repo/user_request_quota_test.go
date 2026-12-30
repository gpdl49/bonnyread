package repo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	request "github.com/gpdl49/bonnyread/internal/domain/request/model"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/user"
)

type requestFixture struct {
	*store.Store
	t       *testing.T
	series  *ent.Entity
	seasons []int64 // Indexed by season number; 0 holds the specials.
	now     time.Time
}

// openRequestFixture has a series with specials and the given number of regular
// seasons, users a and b, and slots tv, tv2, movie and movie2.
func openRequestFixture(t *testing.T, config store.DatabaseConfig, regular int) *requestFixture {
	t.Helper()
	ctx := t.Context()
	db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := &requestFixture{Store: db, t: t, now: time.Date(2026, 5, 4, 3, 2, 1, 500_000_000, time.UTC)}
	for _, id := range []string{"a", "b"} {
		f.must(db.Catalog.User.Create().SetID(id).SetKind("human").SetRole("requester").SetUsername(id).SetUsernameFolded(id).Exec(ctx))
	}
	for id, kind := range map[string]slotdefinition.MediaKind{"tv": "tv", "tv2": "tv", "movie": "movie", "movie2": "movie"} {
		f.must(db.Catalog.SlotDefinition.Create().SetID(id).SetMediaKind(kind).SetName(id).SetQualityFamily("video").SetScoreDomain(id).SetDiscriminator(id).Exec(ctx))
	}
	f.series = f.entity("series", nil, nil)
	for number := range regular + 1 {
		f.seasons = append(f.seasons, f.entity("season", &f.series.ID, &number).ID)
	}
	return f
}

func (f *requestFixture) must(err error) {
	f.t.Helper()
	if err != nil {
		f.t.Fatal(err)
	}
}

func (f *requestFixture) entity(kind entity.Kind, parent *int64, number *int) *ent.Entity {
	f.t.Helper()
	row, err := f.Catalog.Entity.Create().SetKind(kind).SetTitle("T").SetSortTitle("t").SetCleanTitle("t").
		SetNillableParentID(parent).SetNillableNumber(number).SetCatalogState(entity.CatalogStateComplete).Save(f.t.Context())
	f.must(err)
	return row
}

func (f *requestFixture) movie(slot string) request.Scope {
	f.t.Helper()
	row, err := f.Catalog.Item.Create().SetKind("movie").SetTitle("M").SetCleanTitle("m").SetSortKey(1).Save(f.t.Context())
	f.must(err)
	return request.Scope{Kind: "movie", SlotID: slot, ItemID: row.ID}
}

// tv requests the numbered seasons, or the whole series if none are given.
func (f *requestFixture) tv(numbers ...int) request.Scope {
	scope := request.Scope{Kind: "tv", SlotID: "tv", EntityID: f.series.ID}
	for _, n := range numbers {
		scope.ChildEntityIDs = append(scope.ChildEntityIDs, f.seasons[n])
	}
	return scope
}

func (f *requestFixture) input(who string, scope request.Scope) UserRequestInput {
	f.t.Helper()
	quota, err := request.BuiltInQuota(scope.Kind, []user.Role{user.RoleRequester})
	f.must(err)
	return UserRequestInput{Requester: who, Scope: scope, Quota: quota, Now: f.now}
}

func (f *requestFixture) create(input UserRequestInput) (row *ent.Intent, err error) {
	err = f.Transact(f.t.Context(), func(tx *store.Tx) error {
		row, err = CreateUserRequest(f.t.Context(), tx, input)
		return err
	})
	return row, err
}

func (f *requestFixture) mustCreate(input UserRequestInput, units int64) int64 {
	f.t.Helper()
	row, err := f.create(input)
	f.must(err)
	if int64(row.QuotaUnits) != units || row.Status != "pending" || !row.CreatedAt.Equal(input.Now) {
		f.t.Fatalf("created %+v, want %d units", row, units)
	}
	return row.ID
}

func (f *requestFixture) move(id int64, from, to request.Status) {
	f.t.Helper()
	f.must(f.Transact(f.t.Context(), func(tx *store.Tx) error { return TransitionUserRequest(f.t.Context(), tx, id, from, to, "b") }))
}

func (f *requestFixture) used(who string, kind slotdefinition.MediaKind) request.QuotaUsage {
	f.t.Helper()
	quota, err := request.BuiltInQuota(kind, []user.Role{user.RoleRequester})
	f.must(err)
	var usage request.QuotaUsage
	f.must(f.Transact(f.t.Context(), func(tx *store.Tx) error {
		usage, err = UserRequestQuota(f.t.Context(), tx, who, kind, quota, f.now)
		return err
	}))
	return usage
}

func wantOverlap(t *testing.T, err error, ids ...int64) {
	t.Helper()
	var overlap *request.OverlapError
	if !errors.As(err, &overlap) || !slices.Equal(overlap.RequestIDs, ids) {
		t.Fatalf("got %v, want overlap with %v", err, ids)
	}
}

func TestUserRequestQuota(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		f := openRequestFixture(t, config, 12)
		start := f.now

		// A whole series larger than the limit, and one that fills it exactly.
		_, err := f.create(f.input("a", f.tv()))
		var over *request.QuotaError
		if !errors.As(err, &over) || over.Requested != 12 || over.Usage.Used != 0 || *over.Usage.Remaining != 10 || over.Usage.ResetsAt != nil {
			t.Fatalf("whole series: %v %+v", err, over)
		}
		six := f.mustCreate(f.input("a", f.tv(1, 2, 3, 4, 5, 6)), 6)
		f.now = start.Add(time.Hour)
		four := f.mustCreate(f.input("a", f.tv(7, 8, 9, 10)), 4)
		if _, err = f.create(f.input("a", f.tv(11))); !errors.As(err, &over) || over.Usage.Used != 10 ||
			*over.Usage.Remaining != 0 || !over.Usage.ResetsAt.Equal(start.Add(7*24*time.Hour)) {
			t.Fatalf("eleventh season: %v %+v", err, over)
		}
		if n := f.Catalog.Intent.Query().CountX(t.Context()); n != 2 {
			t.Fatalf("refusals stored requests: %d", n)
		}

		// Movies and other users have their own quota.
		for range 10 {
			f.mustCreate(f.input("a", f.movie("movie")), 1)
		}
		if _, err := f.create(f.input("a", f.movie("movie2"))); !errors.As(err, &over) || over.Usage.Used != 10 {
			t.Fatalf("eleventh movie: %v", err)
		}
		f.mustCreate(f.input("b", f.tv(1)), 1)

		// A bypassed request keeps its units but is never counted.
		bypass := f.input("a", f.tv(11, 12))
		bypass.BypassQuota = true
		f.mustCreate(bypass, 2)
		if usage := f.used("a", "tv"); usage.Used != 10 {
			t.Fatalf("bypass was counted: %+v", usage)
		}

		// Approval still counts. Withdrawal and decline return the units.
		f.move(six, request.Pending, request.Approved)
		if usage := f.used("a", "tv"); usage.Used != 10 {
			t.Fatalf("approved usage: %+v", usage)
		}
		f.move(six, request.Approved, request.Withdrawn)
		if usage := f.used("a", "tv"); usage.Used != 4 {
			t.Fatalf("withdrawn usage: %+v", usage)
		}
		f.move(four, request.Pending, request.Declined)
		if usage := f.used("a", "tv"); usage.Used != 0 || usage.ResetsAt != nil {
			t.Fatalf("declined usage: %+v", usage)
		}
	})
}

func TestUserRequestQuotaWindow(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		f := openRequestFixture(t, config, 1)
		start := f.now
		for i := range 10 {
			f.now = start.Add(time.Duration(i) * time.Microsecond)
			f.mustCreate(f.input("a", f.movie("movie")), 1)
		}
		reset := start.Add(7 * 24 * time.Hour)
		f.now = reset.Add(-time.Microsecond)
		var over *request.QuotaError
		if _, err := f.create(f.input("a", f.movie("movie"))); !errors.As(err, &over) || !over.Usage.ResetsAt.Equal(reset) {
			t.Fatalf("before the reset: %v %+v", err, over)
		}
		// At the reset exactly one unit is free.
		f.now = reset
		f.mustCreate(f.input("a", f.movie("movie")), 1)
		if _, err := f.create(f.input("a", f.movie("movie"))); !errors.As(err, &over) || !over.Usage.ResetsAt.Equal(reset.Add(time.Microsecond)) {
			t.Fatalf("after the reset: %v %+v", err, over)
		}
		missing := f.input("a", f.movie("movie"))
		missing.Now = time.Time{}
		if _, err := f.create(missing); err == nil {
			t.Fatal("accepted a request without a clock")
		}
		missing = f.input("a", f.movie("movie"))
		missing.Quota = request.Quota{}
		if _, err := f.create(missing); err == nil {
			t.Fatal("accepted an unresolved quota")
		}
	})
}

func TestUserRequestOverlap(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		f := openRequestFixture(t, config, 5)
		ctx := t.Context()
		one := f.mustCreate(f.input("a", f.tv(1, 2)), 2)
		// A season can also be the target itself.
		three := f.mustCreate(f.input("a", request.Scope{Kind: "tv", SlotID: "tv", EntityID: f.seasons[3]}), 1)
		f.move(three, request.Pending, request.Approved)

		_, err := f.create(f.input("a", f.tv(2, 5)))
		wantOverlap(t, err, one)
		_, err = f.create(f.input("a", f.tv()))
		wantOverlap(t, err, one, three)
		bypass := f.input("a", request.Scope{Kind: "tv", SlotID: "tv", EntityID: f.seasons[3]})
		bypass.BypassQuota = true
		_, err = f.create(bypass)
		wantOverlap(t, err, three)
		if n, usage := f.Catalog.Intent.Query().CountX(ctx), f.used("a", "tv"); n != 2 || usage.Used != 3 {
			t.Fatalf("overlap stored or charged: %d rows, %+v", n, usage)
		}

		// Another season, slot or requester does not overlap.
		f.mustCreate(f.input("a", f.tv(4)), 1)
		slot2 := f.tv(1)
		slot2.SlotID = "tv2"
		f.mustCreate(f.input("a", slot2), 1)
		whole := f.mustCreate(f.input("b", f.tv()), 5)

		// A whole series excludes specials, but covers seasons added later.
		f.mustCreate(f.input("b", f.tv(0)), 1)
		number := 6
		f.seasons = append(f.seasons, f.entity("season", &f.series.ID, &number).ID)
		_, err = f.create(f.input("b", f.tv(6)))
		wantOverlap(t, err, whole)

		// The overlap rule has no time window and reports before the quota.
		f.now = f.now.Add(30 * 24 * time.Hour)
		full := f.input("a", f.tv(1))
		full.Quota.Limit = new(int64(0))
		_, err = f.create(full)
		wantOverlap(t, err, one)

		// Inactive requests do not overlap.
		f.move(one, request.Pending, request.Declined)
		f.move(three, request.Approved, request.Withdrawn)
		f.mustCreate(f.input("a", f.tv(1, 2, 3)), 3)

		// Units without a rule are refused, not guessed.
		episode, err := f.Catalog.Item.Create().SetKind("episode").SetTitle("E").SetCleanTitle("e").SetSortKey(1).SetContainerID(f.seasons[5]).Save(ctx)
		f.must(err)
		if _, err := f.create(f.input("a", request.Scope{Kind: "tv", SlotID: "tv", ItemID: episode.ID})); !errors.Is(err, ErrRequestUnitsUndefined) {
			t.Fatalf("episode units: %v", err)
		}
		empty := f.entity("series", nil, nil)
		if _, err := f.create(f.input("a", request.Scope{Kind: "tv", SlotID: "tv", EntityID: empty.ID})); !errors.Is(err, request.ErrNoSeasons) {
			t.Fatalf("series without seasons: %v", err)
		}
	})
}

// contend starts all attempts together and returns their errors.
func contend(n int, attempt func(int) error) []error {
	start, errs := make(chan struct{}), make([]error, n)
	done := make(chan struct{})
	for i := range n {
		go func() {
			<-start
			errs[i] = attempt(i)
			done <- struct{}{}
		}()
	}
	close(start)
	for range n {
		<-done
	}
	return errs
}

func TestUserRequestContention(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		f := openRequestFixture(t, config, 5)
		ctx := t.Context()

		// 14 distinct movies compete for 10 units.
		inputs := make([]UserRequestInput, 14)
		for i := range inputs {
			inputs[i] = f.input("a", f.movie("movie"))
		}
		var created int
		for _, err := range contend(len(inputs), func(i int) error { _, err := f.create(inputs[i]); return err }) {
			var over *request.QuotaError
			switch {
			case err == nil:
				created++
			case !errors.As(err, &over):
				t.Fatal(err)
			}
		}
		if usage := f.used("a", "movie"); created != 10 || usage.Used != 10 {
			t.Fatalf("created %d, usage %+v", created, usage)
		}

		// Every scope includes season 1, so exactly one can win.
		scopes := []request.Scope{f.tv(), f.tv(1), f.tv(1, 2), f.tv(1, 3), {Kind: "tv", SlotID: "tv", EntityID: f.seasons[1]}}
		tv := make([]UserRequestInput, len(scopes))
		for i, scope := range scopes {
			tv[i] = f.input("a", scope)
		}
		ids := make([]int64, len(tv))
		errs := contend(len(tv), func(i int) error {
			row, err := f.create(tv[i])
			if err == nil {
				ids[i] = row.ID
			}
			return err
		})
		winner := slices.Index(errs, nil)
		if winner < 0 {
			t.Fatalf("no request won: %v", errs)
		}
		for i, err := range errs {
			if i != winner {
				wantOverlap(t, err, ids[winner])
			}
		}

		// Retries of one submission look up the stored response first, as the
		// command layer does, so they replay instead of overlapping.
		retry := f.input("b", f.tv(2))
		submit := func(ctx context.Context, key string, input UserRequestInput) (replayed bool, err error) {
			err = f.Transact(ctx, func(tx *store.Tx) error {
				if _, err := tx.Catalog.Operation.Get(ctx, key); !ent.IsNotFound(err) {
					replayed = err == nil
					return err
				}
				row, err := CreateUserRequest(ctx, tx, input)
				if err != nil {
					return err
				}
				return tx.Catalog.Operation.Create().SetID(key).SetRequestHash("hash").SetStatus(201).
					SetResponse(json.RawMessage(fmt.Sprintf(`{"id":"%d"}`, row.ID))).Exec(ctx)
			})
			return replayed, err
		}
		replays := make([]bool, 6)
		for _, err := range contend(len(replays), func(i int) (err error) { replays[i], err = submit(ctx, "key", retry); return err }) {
			f.must(err)
		}
		if fresh := slices.DeleteFunc(replays, func(r bool) bool { return r }); len(fresh) != 1 || f.used("b", "tv").Used != 1 {
			t.Fatalf("%d fresh submissions, usage %+v", len(fresh), f.used("b", "tv"))
		}
		// A refusal leaves its key unused.
		if _, err := submit(ctx, "refused", retry); err == nil {
			t.Fatal("accepted an overlapping submission")
		}
		if n := f.Catalog.Operation.Query().CountX(ctx); n != 1 {
			t.Fatalf("stored %d operations", n)
		}
	})
}
