package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"ariga.io/atlas/sql/migrate"
	"entgo.io/ent/dialect"

	"github.com/gpdl49/bonnyread/internal/domain/request"
	"github.com/gpdl49/bonnyread/internal/platform/storage"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intentscope"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
)

func TestUserRequestMigration(t *testing.T) {
	for _, engine := range []string{dialect.SQLite, dialect.Postgres} {
		t.Run(engine, func(t *testing.T) {
			if _, err := schemaVersions(engine); err != nil {
				t.Fatal(err)
			}
			dir, err := catalogMigrationDir(engine)
			if err != nil {
				t.Fatal(err)
			}
			files, err := dir.Files()
			if err != nil {
				t.Fatal(err)
			}
			at := slices.IndexFunc(files, func(f migrate.File) bool { return strings.HasSuffix(f.Name(), "_user_requests.sql") })
			if at < 1 {
				t.Fatal("missing user request migration or predecessor")
			}
			for i, file := range files[at:] {
				// Later files may use a D25 pre-release exception.
				if err := LintCatalogMigration(file.Name(), file.Bytes(), i > 0); err != nil {
					t.Fatal(err)
				}
			}
			if engine != dialect.SQLite {
				return
			}
			ctx := t.Context()
			db, err := storage.Open(ctx, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := migrateCatalogDialect(ctx, db.DB, engine, files[at-1].Version()); err != nil {
				t.Fatal(err)
			}
			if _, err := db.DB.ExecContext(ctx, "INSERT INTO movies (id, metadata_id, title, year, slot) VALUES (17,'tmdb:17','Old Title',2025,'HD')"); err != nil {
				t.Fatal(err)
			}
			for _, insert := range []string{
				"INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title) VALUES (8,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'series','Old Series','old series','old series')",
				"INSERT INTO titles (id,created_at,updated_at,kind,media_kind,series_type,entity_id) VALUES (9,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'series','tv','standard',8)",
			} {
				if _, err := db.DB.ExecContext(ctx, insert); err != nil {
					t.Fatal(err)
				}
			}
			titles := dumpTestTable(t, db.DB, "titles")
			before := dumpTestTable(t, db.DB, "movies")
			if err := migrateCatalogDialect(ctx, db.DB, engine, files[at].Version()); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(before, dumpTestTable(t, db.DB, "movies")) {
				t.Fatal("legacy movie changed")
			}
			if !slices.Equal(titles, dumpTestTable(t, db.DB, "titles")) {
				t.Fatal("legacy title changed")
			}
			var count int
			if err := db.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM user_requests").Scan(&count); err != nil || count != 0 {
				t.Fatalf("backfilled requests = %d, %v", count, err)
			}

			next := slices.IndexFunc(files, func(f migrate.File) bool {
				return strings.HasSuffix(f.Name(), "_user_request_quota_bypass.sql")
			})
			for _, insert := range []string{
				"INSERT INTO users (id,kind,username,username_folded,role,created_at,updated_at) VALUES ('u','human','u','u','requester',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP)",
				"INSERT INTO slot_definitions (id,created_at,updated_at,media_kind,name,quality_family,score_domain,discriminator) VALUES ('tv',CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'tv','HD','video','tv','HD')",
				"INSERT INTO user_requests (created_at,updated_at,include_specials,quota_units,status,requested_by,slot_id,entity_id) VALUES (CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,false,3,'pending','u','tv',8)",
			} {
				if _, err := db.DB.ExecContext(ctx, insert); err != nil {
					t.Fatal(err)
				}
			}
			if err := migrateCatalogDialect(ctx, db.DB, engine, files[next].Version()); err != nil {
				t.Fatal(err)
			}
			if err := db.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM user_requests WHERE quota_units = 3 AND NOT ignore_quota").Scan(&count); err != nil || count != 1 {
				t.Fatalf("existing request after bypass column = %d, %v", count, err)
			}
			// The legacy movie drop needs a root and a profile to place the movie.
			bootstrapLegacyMovieRoot(t, db.DB, false)
			if err := migrateCatalogDialect(ctx, db.DB, engine, files[len(files)-1].Version()); err != nil {
				t.Fatal(err)
			}
			if err := db.DB.QueryRowContext(ctx, "SELECT COUNT(*) FROM intents WHERE origin = 'user_request' AND quota_units = 3 AND decline_reason IS NULL AND fulfilled_at IS NULL AND preset IS NULL AND NOT search_on_fulfil").Scan(&count); err != nil || count != 1 {
				t.Fatalf("existing request after decision columns = %d, %v", count, err)
			}
		})
	}
}

func TestUserRequestStorage(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx := t.Context()
		db, err := OpenConfigured(ctx, t.TempDir(), config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for _, id := range []string{"requester", "reviewer"} {
			err := db.Catalog.User.Create().SetID(id).SetKind("human").SetRole("member").SetUsername(id).SetUsernameFolded(id).Exec(ctx)
			if err != nil {
				t.Fatal(err)
			}
		}
		series := mustIngest(t, db, ingestFixture(), true)
		child, err := db.Catalog.Entity.Query().Where(entity.ParentIDEQ(series.ID)).First(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"tv", "movie"} {
			if err := db.Catalog.SlotDefinition.Create().SetID(kind).SetMediaKind(slotdefinition.MediaKind(kind)).SetName("HD").SetQualityFamily("video").SetScoreDomain(kind).SetDiscriminator("HD").Exec(ctx); err != nil {
				t.Fatal(err)
			}
		}
		movie, err := db.Catalog.Item.Create().SetKind("movie").SetTitle("Movie").SetCleanTitle("movie").SetSortKey(1).Save(ctx)
		if err != nil {
			t.Fatal(err)
		}
		tv := request.Scope{Kind: "tv", SlotID: "tv", EntityID: series.ID, ChildEntityIDs: []int64{child.ID}, IncludeSpecials: true}
		film := request.Scope{Kind: "movie", SlotID: "movie", ItemID: movie.ID}
		input := func(who string, scope request.Scope) UserRequestInput {
			return UserRequestInput{Requester: who, Scope: scope, Quota: request.Quota{Days: 7}, Now: time.Now()}
		}
		create := func(who string, scope request.Scope) (int64, error) {
			var id int64
			err := db.Transact(ctx, func(tx *Tx) error {
				row, err := tx.CreateUserRequest(ctx, input(who, scope))
				if err == nil {
					id = row.ID
				}
				return err
			})
			return id, err
		}
		wrongParent, err := db.Catalog.Entity.Create().SetKind("series").SetTitle("Other").SetCleanTitle("other").SetSortTitle("other").Save(ctx)
		if err != nil {
			t.Fatal(err)
		}
		collection, err := db.Catalog.Entity.Create().SetKind("movie_collection").SetTitle("Collection").SetCleanTitle("collection").SetSortTitle("collection").Save(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			who   string
			scope request.Scope
		}{
			{"requester", request.Scope{Kind: "movie", SlotID: "movie", EntityID: collection.ID}},
			{"missing-user", tv},
			{"requester", request.Scope{Kind: "movie", SlotID: "tv", ItemID: movie.ID}},
			{"requester", request.Scope{Kind: "tv", SlotID: "tv", ItemID: movie.ID}},
			{"requester", request.Scope{Kind: "movie", SlotID: "movie", EntityID: series.ID}},
			{"requester", request.Scope{Kind: "tv", SlotID: "tv", EntityID: wrongParent.ID, ChildEntityIDs: tv.ChildEntityIDs}},
			{"requester", request.Scope{Kind: "tv", SlotID: "missing", EntityID: series.ID}},
			{"requester", request.Scope{Kind: "movie", SlotID: "movie", ItemID: 999999}},
		} {
			if _, err := create(tc.who, tc.scope); err == nil {
				t.Fatalf("accepted %+v", tc)
			}
		}
		abort := errors.New("rollback")
		err = db.Transact(ctx, func(tx *Tx) error {
			if _, err := tx.CreateUserRequest(ctx, input("requester", tv)); err != nil {
				return err
			}
			return abort
		})
		if !errors.Is(err, abort) || db.Catalog.Intent.Query().CountX(ctx) != 0 || db.Catalog.IntentScope.Query().CountX(ctx) != 0 {
			t.Fatalf("rollback: %v", err)
		}

		id, err := create("requester", tv)
		if err != nil {
			t.Fatal(err)
		}
		other, err := create("requester", film)
		if err != nil || other == id {
			t.Fatalf("second request: %d %v", other, err)
		}
		movieRequest, err := create("reviewer", film)
		if err != nil {
			t.Fatal(err)
		}
		transition := func(id int64, from, to request.Status, actor string) error {
			return db.Transact(ctx, func(tx *Tx) error { return tx.TransitionUserRequest(ctx, id, from, to, actor) })
		}
		if err := transition(id, request.Pending, request.Declined, "missing"); err == nil {
			t.Fatal("accepted missing decider")
		}
		results := make(chan error, 2)
		for range 2 {
			go func() { results <- transition(id, request.Pending, request.Approved, "reviewer") }()
		}
		first, second := <-results, <-results
		if !(first == nil && errors.Is(second, ErrRequestStateConflict) || second == nil && errors.Is(first, ErrRequestStateConflict)) {
			t.Fatalf("competing decisions: %v, %v", first, second)
		}
		if err := transition(id, request.Approved, request.Withdrawn, "requester"); err != nil {
			t.Fatal(err)
		}
		if err := transition(other, request.Pending, request.Withdrawn, "reviewer"); err != nil {
			t.Fatal(err)
		}
		if err := transition(movieRequest, request.Pending, request.Declined, "reviewer"); err != nil {
			t.Fatal(err)
		}
		if err := transition(movieRequest, request.Declined, request.Approved, "reviewer"); err == nil {
			t.Fatal("approved declined request")
		}
		row := db.Catalog.Intent.Query().Where(intent.IDEQ(id)).WithScope().OnlyX(ctx)
		if row.RequestedBy == nil || *row.RequestedBy != "requester" || row.Status != "withdrawn" || row.QuotaUnits != 1 {
			t.Fatalf("request identity, status or units: %+v", row)
		}
		if row.EntityID == nil || *row.EntityID != series.ID || row.ItemID != nil || row.SlotDefinitionID != "tv" || !row.IncludeSpecials {
			t.Fatalf("TV target: %+v", row)
		}
		if len(row.Edges.Scope) != 1 || row.Edges.Scope[0].EntityID != child.ID {
			t.Fatalf("TV child scope: %+v", row.Edges.Scope)
		}
		if row.DecidedBy == nil || *row.DecidedBy != "reviewer" || row.DecidedAt == nil {
			t.Fatalf("approval attribution: %+v", row)
		}
		if row.WithdrawnBy == nil || *row.WithdrawnBy != "requester" || row.WithdrawnAt == nil {
			t.Fatalf("withdrawal attribution: %+v", row)
		}
		m := db.Catalog.Intent.GetX(ctx, movieRequest)
		if m.Status != "declined" || m.ItemID == nil || *m.ItemID != movie.ID || m.EntityID != nil || db.Catalog.IntentScope.Query().Where(intentscope.IntentIDEQ(m.ID)).ExistX(ctx) {
			t.Fatalf("movie request: %+v", m)
		}
	})
}

func TestDeclineUserRequest(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		f := openRequestFixture(t, config, 5)
		ctx := t.Context()
		decline := func(id int64, actor string, reason *string) error {
			return f.Transact(ctx, func(tx *Tx) error { return tx.DeclineUserRequest(ctx, id, actor, reason) })
		}
		check := func(id int64, status intent.Status, reason *string) {
			t.Helper()
			row := f.Catalog.Intent.GetX(ctx, id)
			if row.Status != status || (row.DeclineReason == nil) != (reason == nil) || (reason != nil && *row.DeclineReason != *reason) {
				t.Fatalf("request %+v, want %s with reason %v", row, status, reason)
			}
		}
		one := f.mustCreate(f.input("a", f.tv(1)), 1)
		check(one, "pending", nil)

		// Nothing is written for an invalid reason or actor, or on rollback.
		if err := decline(one, "b", new(strings.Repeat("é", 513))); !errors.Is(err, request.ErrInvalidDeclineReason) {
			t.Fatalf("long reason: %v", err)
		}
		if err := decline(one, " ", new("reason")); err == nil {
			t.Fatal("accepted a blank actor")
		}
		abort := errors.New("rollback")
		if err := f.Transact(ctx, func(tx *Tx) error {
			if err := tx.DeclineUserRequest(ctx, one, "b", new("reason")); err != nil {
				return err
			}
			return abort
		}); !errors.Is(err, abort) {
			t.Fatal(err)
		}
		check(one, "pending", nil)

		// The limit is in characters. The first decision wins.
		full := strings.Repeat("é", 512)
		f.must(decline(one, "b", new("  "+full+"\n")))
		check(one, "declined", &full)
		if row := f.Catalog.Intent.GetX(ctx, one); row.DecidedBy == nil || *row.DecidedBy != "b" || row.DecidedAt == nil {
			t.Fatalf("decline attribution: %+v", row)
		}
		if err := decline(one, "a", new("again")); !errors.Is(err, ErrRequestStateConflict) {
			t.Fatalf("stale decline: %v", err)
		}
		check(one, "declined", &full)

		// Other decisions stay without a reason, and block a later decline.
		two := f.mustCreate(f.input("a", f.tv(2)), 1)
		f.move(two, request.Pending, request.Approved)
		if err := decline(two, "b", new("late")); !errors.Is(err, ErrRequestStateConflict) {
			t.Fatalf("decline after approval: %v", err)
		}
		check(two, "approved", nil)
		f.move(two, request.Approved, request.Withdrawn)
		check(two, "withdrawn", nil)

		// The reason is optional.
		three := f.mustCreate(f.input("a", f.tv(3)), 1)
		f.must(decline(three, "b", new(" \t")))
		check(three, "declined", nil)
		four := f.mustCreate(f.input("a", f.tv(4)), 1)
		f.must(decline(four, "b", nil))
		check(four, "declined", nil)
		five := f.mustCreate(f.input("a", f.tv(5)), 1)
		f.move(five, request.Pending, request.Declined)
		check(five, "declined", nil)
	})
}
