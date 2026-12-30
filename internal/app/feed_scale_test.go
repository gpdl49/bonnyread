package app

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	moviecatalog "github.com/gpdl49/bonnyread/internal/kinds/movie/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func TestFeedMatchingScale(t *testing.T) {
	checkPlatformEngines(t, func(t *testing.T, database store.DatabaseConfig) {
		ctx := t.Context()
		f := newTVImportFixture(t, database)
		app, db := f.app, f.app.store.Catalog
		db.Item.UpdateOneID(f.slot.ItemID).SetRuntimeMin(42).ExecX(ctx)
		var moviePlacement int64
		runtime := 118
		for n := 1; n <= 9; n++ {
			movie := newTestMovie(t, app.store, moviecatalog.MovieInput{
				Title: fmt.Sprintf("Matched Harbor %d", n), Year: 2024, RuntimeMinutes: &runtime,
			})
			moviePlacement = movie.TitleSlotID
		}
		seedFeedScale(f, moviePlacement)

		server := httptest.NewServer(http.NotFoundHandler())
		t.Cleanup(server.Close)
		enabled := true
		created, _, err := app.CreateIndexer(ctx, gen.IndexerCreate{
			Name: "Scale fixture", Driver: "newznab", BaseUrl: server.URL, EnableRss: &enabled,
		})
		f.must(err)
		id := created.Id.String()
		rows := make([]*ent.IndexerDiscoveredRelease, 0, 100)
		links := map[string]string{}
		f.must(app.store.Transact(ctx, func(tx *store.Tx) error {
			for n := 0; n < 100; n++ {
				title, cat := fmt.Sprintf("Absent.Story.%d.2024.1080p.WEB-DL.H264-Test", n), 2000
				switch {
				case n == 0:
					title, cat = tvImportRelease, 5000
				case n <= 9:
					title = fmt.Sprintf("Matched.Harbor.%d.2024.1080p.WEB-DL.H264-Test", n)
				case n >= 50:
					title, cat = fmt.Sprintf("Absent.Signal.%d.S01E02.1080p.WEB-DL.H264-Test", n), 5000
				}
				release := acquisition.Release{Protocol: model.ProtocolUsenet, Key: fmt.Sprintf("%064x", n),
					Title: title, Size: 1_500_000_000, Categories: []int{cat}}
				row, err := tx.Catalog.IndexerDiscoveredRelease.Create().SetIndexerID(id).
					SetReleaseKey(managed.ManagedResultID(id, release.Key)).SetRelease(release).Save(ctx)
				if err != nil {
					return err
				}
				rows = append(rows, row)
				links[strconv.Itoa(row.ID)] = server.URL + "/episode.nzb"
			}
			return nil
		}))
		indexer := db.Indexer.GetX(ctx, id)
		for _, row := range rows {
			row.Edges.Indexer = indexer
		}
		at := time.Now()
		movies, err := app.movieSearch().PrepareFeed(ctx, rows, links)
		f.must(err)
		tv, err := app.tvSearch().PrepareFeed(ctx, rows, links)
		f.must(err)
		matching := time.Since(at)
		if movies == nil || tv == nil || movies.EvaluatedTitles != 9 || tv.EvaluatedTitles != 1 {
			t.Fatalf("evaluated movies = %+v, TV = %+v", movies, tv)
		}
		at = time.Now()
		f.must(app.store.Transact(ctx, func(tx *store.Tx) error {
			if err := movies.Commit(ctx, tx); err != nil {
				return err
			}
			return tv.Commit(ctx, tx)
		}))
		t.Logf("100 feed releases, %d titles evaluated, read-side matching and evaluation %s, write transaction %s",
			movies.EvaluatedTitles+tv.EvaluatedTitles, matching, time.Since(at))
		if got := db.ReleaseDecision.Query().CountX(ctx); got != 18 {
			t.Fatalf("release decision rows = %d, want 9 RSS decisions and 9 grabs", got)
		}
		if got := db.GrabDecision.Query().CountX(ctx); got != 10 {
			t.Fatalf("grab decision rows = %d, want 10", got)
		}
	})
}

// seedFeedScale uses set inserts so fixture creation does not dominate the
// app test. The unmatched library is monitored and has real episode slots.
func seedFeedScale(f tvImportFixture, moviePlacement int64) {
	f.Helper()
	ctx := f.Context()
	db := f.app.store.Catalog
	movieSlot := db.TitleSlot.GetX(ctx, moviePlacement)
	f.must(f.app.store.Transact(ctx, func(tx *store.Tx) error {
		commands := []struct {
			query string
			args  []any
		}{
			{query: `WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<4991)
				INSERT INTO items (created_at,updated_at,kind,title,clean_title,sort_key,catalog_state)
				SELECT CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'movie','Unrelated Film '||n,'unrelated film '||n,n,'complete' FROM seq`},
			{query: `INSERT INTO titles (created_at,updated_at,kind,media_kind,item_id)
				SELECT CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'movie','movie',id FROM items WHERE clean_title LIKE 'unrelated film %'`},
			{query: `INSERT INTO title_slots (created_at,updated_at,title_id,slot_definition_id,root_folder_id,path,quality_profile_id,monitored)
				SELECT CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,titles.id,?,?,items.clean_title,?,true FROM titles JOIN items ON items.id=titles.item_id
				WHERE items.clean_title LIKE 'unrelated film %'`, args: []any{movieSlot.SlotDefinitionID, movieSlot.RootFolderID, movieSlot.QualityProfileID}},
			{query: `INSERT INTO item_slots (created_at,updated_at,item_id,title_slot_id,slot_definition_id,monitored)
				SELECT CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,titles.item_id,title_slots.id,title_slots.slot_definition_id,true
				FROM title_slots JOIN titles ON titles.id=title_slots.title_id WHERE title_slots.path LIKE 'unrelated film %'`},
			{query: `WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<1999)
				INSERT INTO entities (created_at,updated_at,kind,title,sort_title,clean_title,catalog_state)
				SELECT CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'series','Unrelated Show '||n,'Unrelated Show '||n,'unrelated show '||n,'complete' FROM seq`},
			{query: `INSERT INTO entities (created_at,updated_at,kind,title,sort_title,clean_title,parent_id,number,catalog_state)
				SELECT CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'season','Season 1','Season 1','season 1',id,1,'complete' FROM entities WHERE clean_title LIKE 'unrelated show %'`},
			{query: `INSERT INTO titles (created_at,updated_at,kind,media_kind,series_type,entity_id)
				SELECT CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'series','tv','standard',id FROM entities WHERE clean_title LIKE 'unrelated show %'`},
			{query: `INSERT INTO title_slots (created_at,updated_at,title_id,slot_definition_id,root_folder_id,path,quality_profile_id,monitored)
				SELECT CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,titles.id,?,?,entities.clean_title,?,true FROM titles JOIN entities ON entities.id=titles.entity_id
				WHERE entities.clean_title LIKE 'unrelated show %'`, args: []any{f.place.SlotDefinitionID, f.place.RootFolderID, f.place.QualityProfileID}},
			{query: `WITH RECURSIVE seq(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM seq WHERE n<50)
				INSERT INTO items (created_at,updated_at,kind,title,clean_title,sort_key,catalog_state,container_id)
				SELECT CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,'episode','Episode '||n,'scale episode '||n,n,'complete',seasons.id
				FROM entities seasons JOIN entities series ON series.id=seasons.parent_id CROSS JOIN seq
				WHERE series.clean_title LIKE 'unrelated show %' OR (series.id=? AND n>1)`, args: []any{f.series}},
			{query: `INSERT INTO episode_infos (id,created_at,updated_at,season_number,episode_number,season_id)
				SELECT id,CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,1,CAST(sort_key AS integer)+CASE WHEN container_id=? THEN 1 ELSE 0 END,container_id
				FROM items WHERE clean_title LIKE 'scale episode %'`, args: []any{f.info.SeasonID}},
			{query: `INSERT INTO item_slots (created_at,updated_at,item_id,title_slot_id,slot_definition_id,monitored)
				SELECT CURRENT_TIMESTAMP,CURRENT_TIMESTAMP,items.id,title_slots.id,title_slots.slot_definition_id,true
				FROM items JOIN entities seasons ON seasons.id=items.container_id JOIN titles ON titles.entity_id=seasons.parent_id
				JOIN title_slots ON title_slots.title_id=titles.id WHERE items.clean_title LIKE 'scale episode %'`},
		}
		for i, command := range commands {
			if _, err := tx.SQL.ExecContext(ctx, store.Bind(tx.IsPostgres(), command.query), command.args...); err != nil {
				return fmt.Errorf("seed scale fixture statement %d: %w", i+1, err)
			}
		}
		return nil
	}))
}
