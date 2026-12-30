package app

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/metadatarefresh"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
)

func TestInitialMovieRefreshPassesBackfill(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		at := time.Date(2031, 6, 1, 0, 0, 0, 0, time.UTC)
		var seconds atomic.Int64
		seconds.Store(at.Unix())
		now := func() time.Time { return time.Unix(seconds.Load(), 0).UTC() }
		const oldCount, requestCount, releasedCount = 5000, 20, 15
		var requests struct {
			sync.Mutex
			details []int
		}
		provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/3/authentication" {
				fmt.Fprint(w, `{"success":true}`)
				return
			}
			path, ok := strings.CutPrefix(r.URL.Path, "/3/movie/")
			id, err := strconv.Atoi(path)
			if !ok || err != nil {
				t.Errorf("unexpected TMDb request %s", r.URL.Path)
				http.NotFound(w, r)
				return
			}
			requests.Lock()
			requests.details = append(requests.details, id)
			requests.Unlock()
			date := "2031-05-01"
			if id > oldCount+releasedCount {
				date = "2031-08-01"
			}
			fmt.Fprintf(w, `{"id":%d,"title":"Fixture movie","release_date":"2031-05-01","release_dates":{"results":[
				{"iso_3166_1":"US","release_dates":[{"type":4,"release_date":%q}]}]}}`, id, date)
		}))
		defer provider.Close()
		cfg := indexerTestConfig(t)
		cfg.Database, cfg.TMDbOrigin = database, provider.URL
		app := openTestApp(t, cfg)
		app.credentials.SetClockForTest(now)
		db := app.store
		if err := credentials.SetUser(ctx, db.Catalog, projectkeys.TMDb, credentials.KindAPIKey, "fixture-key"); err != nil {
			t.Fatal(err)
		}
		db.Catalog.Indexer.Create().SetID(uuid.NewString()).SetName("Synthetic availability").SetDriver(indexer.DriverNewznab).
			SetBaseURL("http://127.0.0.1:1").SetMovieCategories([]int{2000}).SetTags([]string{}).SetSearchParameters(map[string][]string{}).
			SetLimits(acquisition.Limits{}).SetEnableAutoSearch(true).ExecX(ctx)
		app.managed.SetBudgetForTest(func(context.Context, string, string) (int, time.Time, error) {
			return -1, time.Time{}, nil
		})
		seedRootlessMovies(t, db, oldCount)

		// The movies already have catalog IDs when the request's Title
		// and first monitored slot are created.
		var requested []int64
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			slot, err := moviecatalog.EnsureMovieRequestSlot(ctx, tx, Slot)
			if err != nil {
				return err
			}
			for i := range requestCount {
				input := moviecatalog.MovieInput{Title: "Fixture movie", Year: 2031, ExternalIDs: []string{fmt.Sprintf("tmdb:%d", oldCount+i+1)}}
				id, err := moviecatalog.EnsureRequestedMovieItem(ctx, tx, input)
				if err != nil {
					return err
				}
				plan, err := moviecatalog.PlanRequestedMovie(ctx, tx, id, slot)
				if err != nil {
					return err
				}
				if _, _, err := moviecatalog.EnsureRequestedMovie(ctx, tx, id, slot, plan, now()); err != nil {
					return err
				}
				if _, err := app.managed.QueueItemSearch(ctx, tx, id, searchintent.LaneAdded, "request_fulfilled", nil); err != nil {
					return err
				}
				requested = append(requested, id)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if n := db.Catalog.MetadataRefresh.Query().Where(metadatarefresh.ItemIDIn(requested...),
			metadatarefresh.PriorityEQ(metadatarefresh.PriorityChange), metadatarefresh.NextDueAtEQ(at)).CountX(ctx); n != requestCount {
			t.Fatalf("created %d due-now request roots, want %d", n, requestCount)
		}
		dispatch := func(want int) {
			t.Helper()
			budgets, err := app.managed.SearchBudgets(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Transact(ctx, func(tx *store.Tx) error {
				n, err := app.managed.DispatchSearchQueue(ctx, tx, budgets)
				if err == nil && n != want {
					return fmt.Errorf("dispatched %d searches, want %d", n, want)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
		}
		dispatch(0)
		if err := app.metadataRefreshJobs().Plan(ctx); err != nil {
			t.Fatal(err)
		}
		if n := db.Catalog.MetadataRefresh.Query().Where(metadatarefresh.PriorityEQ(metadatarefresh.PriorityBackground)).CountX(ctx); n != oldCount {
			t.Fatalf("created %d legacy backfill roots, want %d", n, oldCount)
		}
		if err := db.Queue.Start(ctx); err != nil {
			t.Fatal(err)
		}
		defer func() {
			stop, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			if err := db.Queue.Stop(stop); err != nil {
				t.Error(err)
			}
		}()
		deadline := time.Now().Add(15 * time.Second)
		for db.Catalog.MetadataRefresh.Query().Where(metadatarefresh.LastSuccessAtNotNil()).CountX(ctx) < requestCount+1 {
			if time.Now().After(deadline) {
				t.Fatal("the first planner batch did not finish")
			}
			time.Sleep(25 * time.Millisecond)
		}
		requests.Lock()
		details := append([]int(nil), requests.details...)
		requests.Unlock()
		if len(details) != requestCount+1 || details[requestCount] != 1 {
			t.Fatalf("requests = %v; want all 20 new movies before the first legacy backfill", details)
		}
		if err := db.Queue.Stop(ctx); err != nil {
			t.Fatal(err)
		}
		dispatched := db.Catalog.SearchIntent.Query().Where(searchintent.ItemIDIn(requested...), searchintent.DispatchedAtNotNil())
		// A dispatch worker can already have used part of the first
		// minute's allowance by the time the metadata queue drains.
		already := dispatched.CountX(ctx)
		if already > 10 {
			t.Fatalf("dispatched %d searches before the added-lane budget reset", already)
		}
		dispatch(10 - already)
		seconds.Store(at.Add(time.Minute).Unix())
		dispatch(releasedCount - 10)
		if n := dispatched.CountX(ctx); n != releasedCount {
			t.Fatalf("dispatched %d released requests, want %d", n, releasedCount)
		}
	})
}

func seedRootlessMovies(t *testing.T, db *store.Store, count int) {
	t.Helper()
	ctx := t.Context()
	for first := 1; first <= count; first += 200 {
		size := min(200, count-first+1)
		items := make([]*ent.ItemCreate, size)
		for i := range items {
			items[i] = db.Catalog.Item.Create().SetTitle("Legacy Movie").SetCleanTitle("legacy movie").SetKind(item.KindMovie).SetSortKey(0)
		}
		saved := db.Catalog.Item.CreateBulk(items...).SaveX(ctx)
		titles := make([]*ent.TitleCreate, size)
		ids := make([]*ent.ExternalIDCreate, size)
		for i, row := range saved {
			titles[i] = db.Catalog.Title.Create().SetKind(title.KindMovie).SetMediaKind(title.MediaKindMovie).SetItemID(row.ID)
			ids[i] = db.Catalog.ExternalID.Create().SetProvider("tmdb").SetNamespace("movie").
				SetValue(strconv.Itoa(first + i)).SetItemID(row.ID)
		}
		db.Catalog.Title.CreateBulk(titles...).ExecX(ctx)
		db.Catalog.ExternalID.CreateBulk(ids...).ExecX(ctx)
	}
}
