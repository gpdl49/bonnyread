package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river/rivertype"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"
	"github.com/gpdl49/bonnyread/internal/domain/identity/access"
	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/grabdecision"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/indexer"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/searchintent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestMovieAvailabilityGatesAutomaticSearchAndRSS(t *testing.T) {
	run := func(t *testing.T, postgres bool) {
		for _, minimum := range []titleslot.MinimumAvailability{
			titleslot.MinimumAvailabilityAnnounced, titleslot.MinimumAvailabilityInCinemas, titleslot.MinimumAvailabilityReleased,
		} {
			t.Run(string(minimum), func(t *testing.T) {
				cfg := indexerTestConfig(t)
				if postgres {
					cfg.Database = store.PostgreSQL(storetest.PostgresDSN(t))
				}
				h := newAutograbHarnessFor(t, openTestApp(t, cfg))
				h.useUpgradeProfile()
				ctx, client := h.ctx, h.app.store.Catalog
				var stamp atomic.Int64
				start := time.Date(2031, 6, 1, 0, 0, 0, 0, time.UTC)
				stamp.Store(start.Unix())
				h.app.credentials.SetClockForTest(func() time.Time { return time.Unix(stamp.Load(), 0).UTC() })
				titleSlot := client.TitleSlot.Query().OnlyX(ctx)
				titleSlot.Update().SetMinimumAvailability(minimum).ExecX(ctx)
				server := httptest.NewServer(nil)
				server.Close()
				client.Indexer.Create().SetID(h.indexer).SetName("Synthetic availability").SetDriver(indexer.DriverNewznab).
					SetBaseURL(server.URL).SetMovieCategories([]int{2000}).SetTags([]string{}).SetSearchParameters(map[string][]string{}).
					SetLimits(acquisition.Limits{}).SetEnableRss(true).SetEnableAutoSearch(true).ExecX(ctx)
				h.app.managed.SetBudgetForTest(func(context.Context, string, string) (int, time.Time, error) {
					return -1, time.Time{}, nil
				})
				project := func(cinema, digital string) json.RawMessage {
					return json.RawMessage(fmt.Sprintf(`{"release_dates":[{"iso_3166_1":"US","release_dates":[
						{"type":3,"release_date":%q},{"type":4,"release_date":%q},{"type":5,"release_date":"2031-06-20"}]}]}`, cinema, digital))
				}
				client.Item.UpdateOneID(h.movie).SetTmdbMetadata(project("2031-06-03", "2031-06-05")).ExecX(ctx)
				err := h.app.store.Transact(ctx, func(tx *store.Tx) error {
					_, err := h.app.managed.QueueItemSearch(ctx, tx, h.movie, searchintent.LaneAdded, "added", nil)
					return err
				})
				if err != nil {
					t.Fatal(err)
				}
				dispatch := func(want int) {
					t.Helper()
					budgets, err := h.app.managed.SearchBudgets(ctx)
					if err != nil {
						t.Fatal(err)
					}
					if err := h.app.store.Transact(ctx, func(tx *store.Tx) error {
						got, err := h.app.managed.DispatchSearchQueue(ctx, tx, budgets)
						if err != nil {
							return err
						}
						if got != want {
							return fmt.Errorf("dispatched %d searches, want %d", got, want)
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
				}
				release := h.candidate(webAlpha, start)
				if minimum == titleslot.MinimumAvailabilityAnnounced {
					dispatch(1)
					if result := h.run(grabdecision.SourceRss, start, release); result.Grabbed == nil {
						t.Fatalf("announced release was not grabbed: %+v", result)
					}
					return
				}
				firstDue := start.AddDate(0, 0, 2)
				if minimum == titleslot.MinimumAvailabilityReleased {
					firstDue = start.AddDate(0, 0, 4)
				}
				dispatch(0)
				intent := client.SearchIntent.Query().OnlyX(ctx)
				if intent.NotBefore == nil || !intent.NotBefore.Equal(firstDue) {
					t.Fatalf("search date = %v, want %v", intent.NotBefore, firstDue)
				}
				payload := release.Release
				link := payload.Download
				payload.Download, payload.Categories = "", []int{2000}
				row := client.IndexerDiscoveredRelease.Create().SetIndexerID(h.indexer).
					SetReleaseKey(managed.ManagedResultID(h.indexer, payload.Key)).SetRelease(payload).SetDiscoveredAt(start).SaveX(ctx)
				row.Edges.Indexer = client.Indexer.GetX(ctx, h.indexer)
				prepared, err := h.app.movieSearch().PrepareFeed(ctx, []*ent.IndexerDiscoveredRelease{row},
					map[string]string{strconv.Itoa(row.ID): link})
				if err != nil || prepared == nil {
					t.Fatalf("prepare RSS availability hold: %v", err)
				}
				if err := h.app.store.Transact(ctx, func(tx *store.Tx) error {
					return prepared.Commit(ctx, tx)
				}); err != nil {
					t.Fatal(err)
				}
				hold := h.holds()[webAlpha]
				if hold == nil || !hold.DueAt.Equal(firstDue) || len(h.downloads()) != 0 ||
					h.latest(webAlpha).Verdict != grabdecision.VerdictHeld {
					t.Fatalf("RSS hold = %+v, want hold until %v", hold, firstDue)
				}
				rows, err := h.app.wantedQueries(client).WaitingMovies(ctx, wanted.Filter{})
				if err != nil || len(rows.Items) != 1 || rows.Items[0].MovieAvailability.Available {
					t.Fatalf("wanted movie is missing its availability explanation: %+v, %v", rows, err)
				}
				if err := h.app.store.Transact(ctx, func(tx *store.Tx) error {
					if err := tx.Catalog.Item.UpdateOneID(h.movie).SetTmdbMetadata(project("2031-06-04", "2031-06-06")).Exec(ctx); err != nil {
						return err
					}
					return h.app.movieSearch().WakeAvailability(ctx, tx, h.movie)
				}); err != nil {
					t.Fatal(err)
				}
				stamp.Store(firstDue.Unix())
				dispatch(0)
				nextDue := firstDue.AddDate(0, 0, 1)
				if result := h.run(grabdecision.SourceResolve, firstDue); result.Held == "" || !result.DueAt.Equal(nextDue) {
					t.Fatalf("old wake time = %+v, want hold until %v", result, nextDue)
				}
				stamp.Store(nextDue.Unix())
				dispatch(1)
				if result := h.run(grabdecision.SourceResolve, nextDue); result.Grabbed == nil {
					t.Fatalf("due release was not grabbed: %+v", result)
				}
			})
		}
	}
	t.Run("sqlite", func(t *testing.T) { run(t, false) })
	t.Run("postgres", func(t *testing.T) { run(t, true) })
}

func TestMovieAvailabilityHTTP(t *testing.T) {
	h := openIdentityApp(t, nil)
	owner := credential{cookie: h.login()}
	newTestMovie(t, h.core.store, moviecatalog.MovieInput{Title: "Lantern Harbor"})
	items := h.send(http.MethodGet, "/api/v1/items", "", owner)
	h.expect(items, http.StatusOK, "")
	var page struct{ Items []gen.Item }
	if err := json.Unmarshal(items.Body.Bytes(), &page); err != nil || len(page.Items) != 1 {
		t.Fatalf("list response = %s, %v", items.Body.String(), err)
	}
	path := "/api/v1/items/" + page.Items[0].Id + "/availability"
	h.expect(h.send(http.MethodPut, path, `{"minimumAvailability":"in_cinemas"}`, owner), http.StatusNoContent, "")
	items = h.send(http.MethodGet, "/api/v1/items", "", owner)
	h.expect(items, http.StatusOK, "")
	page.Items = nil
	if err := json.Unmarshal(items.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	m := page.Items[0]
	if m.MinimumAvailability == nil || *m.MinimumAvailability != "in_cinemas" || m.AvailabilityPending == nil ||
		!*m.AvailabilityPending || m.AvailableOn != nil {
		t.Fatalf("movie after edit = %+v", m)
	}
	available := newTestMovie(t, h.core.store, moviecatalog.MovieInput{Title: "Already Released"})
	missing := h.send(http.MethodGet, "/api/v1/wanted/missing?mediaKind=movie", "", owner)
	h.expect(missing, http.StatusOK, "")
	if list := decode[gen.WantedPage](t, missing); len(list.Items) != 1 || list.Items[0].ItemId != available.APIID() {
		t.Fatalf("default missing list included unavailable movies: %+v", list)
	}
	waiting := h.send(http.MethodGet, "/api/v1/wanted/missing?mediaKind=movie&awaitingAvailability=true", "", owner)
	h.expect(waiting, http.StatusOK, "")
	list := decode[gen.WantedPage](t, waiting)
	if len(list.Items) != 1 || list.Items[0].AvailabilityPending == nil || !*list.Items[0].AvailabilityPending ||
		len(list.Items[0].Reasons) != 1 || string(list.Items[0].Reasons[0]) != "awaiting_availability" {
		t.Fatalf("waiting movies after edit = %+v", list)
	}
}

func TestMovieSearchHoldGatesQueueAndRSS(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		cfg := indexerTestConfig(t)
		cfg.Database = database
		h := newAutograbHarnessFor(t, openTestApp(t, cfg))
		h.useUpgradeProfile()
		ctx := h.ctx
		slot := h.app.store.Catalog.ItemSlot.Query().OnlyX(ctx)
		slot.Update().SetSearchHold(true).ExecX(ctx)
		now := time.Now().UTC()
		if result := h.run(grabdecision.SourceRss, now, h.candidate(webAlpha, now)); result.Grabbed != nil || len(h.downloads()) != 0 || len(h.holds()) != 0 {
			t.Fatalf("held movie acquired an RSS release: %+v", result)
		}
		if err := h.app.store.Transact(ctx, func(tx *store.Tx) error {
			_, err := h.app.managed.QueueItemSearch(ctx, tx, h.movie, searchintent.LaneRedownload, "test", nil)
			if err != nil {
				return err
			}
			_, err = h.app.managed.DispatchSearchQueue(ctx, tx, nil)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		intent := h.app.store.Catalog.SearchIntent.Query().OnlyX(ctx)
		if intent.State != searchintent.StateDropped || intent.Outcome == nil || intent.Outcome.Reason != "search_hold" {
			t.Fatalf("automatic search was not dropped for the hold: %+v", intent)
		}
		// Older request fulfilment jobs use the same envelope as a manual
		// search, even though the requester did not clear the hold.
		const searchID = "request-search"
		db := h.app.store
		db.Catalog.Search.Create().SetID(searchID).SetItemID(h.movie).ExecX(ctx)
		queued, err := db.Queue.Insert(ctx, workflow.Args{Action: "search", Target: searchID, ItemID: h.movie, Requester: "requester"}, nil)
		if err != nil {
			t.Fatal(err)
		}
		runFoldedQueue(t, db, map[int64]rivertype.JobState{queued.Job.ID: rivertype.JobStateCompleted})
		if search := db.Catalog.Search.GetX(ctx, searchID); search.State != "failed" {
			t.Fatalf("request search ran for the held movie: %+v", search)
		}
		owner := httpapi.WithPrincipal(ctx, access.Principal{UserID: "fixture-owner", Grants: []string{"*"}})
		if err := h.app.ClearLibrarySearchHold(owner, slot.ID); err != nil {
			t.Fatal(err)
		}
		if h.app.store.Catalog.ItemSlot.GetX(ctx, slot.ID).SearchHold {
			t.Fatal("search again left the hold set")
		}
	})
}
