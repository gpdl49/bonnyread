package wanted_test

import (
	"context"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/backlog"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/library/wanted"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser/arr"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

// BenchmarkTVCutoff100k measures a covered library with one eligible
// upgrade at the end. Include setup and SQL indexes on both store engines.
func BenchmarkTVCutoff100k(b *testing.B) {
	bench := func(b *testing.B, config store.DatabaseConfig) {
		ctx := b.Context()
		db, err := store.OpenConfigured(ctx, b.TempDir(), config, store.BackupOptions{})
		if err != nil {
			b.Fatal(err)
		}
		b.Cleanup(func() { db.Close() })
		library := seed(b, ctx, db.Catalog)
		profile := db.Catalog.QualityProfile.Create().SetName("100k cutoff profile").
			SetMediaKind("tv").SetItems([]model.QualityProfileItem{
			{Name: "WEBDL-720p", Qualities: []string{"WEBDL-720p"}, Allowed: true},
			{Name: "WEBDL-1080p", Qualities: []string{"WEBDL-1080p"}, Allowed: true},
		}).SetCutoff("WEBDL-1080p").SetUpgradesAllowed(true).SaveX(ctx)
		library.tvSlot.Update().SetQualityProfileID(profile.ID).SetMonitored(true).ExecX(ctx)
		insert := func(stmt string, args ...any) {
			b.Helper()
			if _, err := db.State.DB.ExecContext(ctx, store.Bind(db.IsPostgres(), stmt), args...); err != nil {
				b.Fatal(err)
			}
		}
		const episodes = "WITH RECURSIVE episodes(n) AS (VALUES(1) UNION ALL SELECT n+1 FROM episodes WHERE n<100000) "
		insert(episodes+`INSERT INTO items (id, created_at, updated_at, kind, title, clean_title, sort_key, catalog_state, container_id, release_at, runtime_min)
			SELECT 1000000+n, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 'episode', 'Episode', 'episode', n, 'complete', ?, ?, 42 FROM episodes`,
			library.seasons[1].ID, now.Add(-24*time.Hour))
		insert(episodes+`INSERT INTO episode_infos (id, created_at, updated_at, season_number, episode_number, season_id)
			SELECT 1000000+n, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 1, n, ? FROM episodes`, library.seasons[1].ID)
		insert(episodes+`INSERT INTO item_slots (id, created_at, updated_at, item_id, title_slot_id, slot_definition_id, monitored, coverage)
			SELECT 1000000+n, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP, 1000000+n, ?, 'tv-test', TRUE, 'complete' FROM episodes`, library.tvSlot.ID)
		insert(episodes+`INSERT INTO catalog_files (id, created_at, updated_at, path, size_bytes, quality, title_slot_id, root_folder_id)
			SELECT 1000000+n, CURRENT_TIMESTAMP, CURRENT_TIMESTAMP,
				CAST(n AS text) || '/Synthetic.Show.' || CAST(n AS text) || '.S01E02.' || CASE WHEN n=100000 THEN '720p' ELSE '1080p' END || '.WEB-DL.mkv',
				1000000000, CASE WHEN n=100000 THEN 'WEBDL-720p' ELSE 'WEBDL-1080p' END, ?, 'tv' FROM episodes`, library.tvSlot.ID)
		insert(episodes + `INSERT INTO catalog_file_links (created_at, file_id, item_slot_id)
			SELECT CURRENT_TIMESTAMP, 1000000+n, 1000000+n FROM episodes`)
		for _, table := range []string{"items", "episode_infos", "item_slots", "catalog_files", "catalog_file_links"} {
			insert("ANALYZE " + table)
		}
		engine := arr.Engine{}
		queries := func() *wanted.Queries {
			return &wanted.Queries{Client: db.Catalog, Now: func() time.Time { return now }, Cutoff: wanted.NewCutoffBatch(db.Catalog,
				func(ctx context.Context, p *ent.QualityProfile, kind string) (*evaluate.Compiled, error) {
					return evaluation.CompileProfileForDomain(ctx, engine, db.Catalog, p, kind)
				}, func(ctx context.Context, files []*ent.CatalogFile, kind string, scores bool) (map[int64]evaluate.Incumbent, error) {
					return importing.CutoffFileHolders(ctx, engine, db.Catalog, files, kind, scores)
				})}
		}
		b.Run("wanted", func(b *testing.B) {
			for b.Loop() {
				page, err := queries().CutoffUnmet(ctx, wanted.Filter{MediaKind: "tv", Limit: 50})
				if err != nil || len(page.Items) != 1 || page.Items[0].ItemSlotID != 1100000 {
					b.Fatalf("cutoff page: %+v, %v", page, err)
				}
			}
		})
		b.Run("backlog", func(b *testing.B) {
			rule := backlog.Rule{MediaKind: "tv", Reasons: []string{string(wanted.CutoffUnmet)}, PostReleaseGrace: 6 * time.Hour}
			for b.Loop() {
				set, err := backlog.Candidates(ctx, engine, db.Catalog, queries(), rule, now)
				if err != nil || len(set.Candidates) != 1 || set.Candidates[0].ItemSlotID != 1100000 {
					b.Fatalf("backlog cutoff: %+v, %v", set, err)
				}
			}
		})
		insert(`UPDATE catalog_files SET quality = 'WEBDL-720p', path = replace(path, '1080p', '720p')
			WHERE id BETWEEN 1000001 AND 1000060`)
		b.Run("first-page", func(b *testing.B) {
			for b.Loop() {
				page, err := queries().CutoffUnmet(ctx, wanted.Filter{MediaKind: "tv", Limit: 50})
				if err != nil || len(page.Items) != 50 || page.NextCursor == "" {
					b.Fatalf("cutoff page: %+v, %v", page, err)
				}
			}
		})
	}
	b.Run("sqlite", func(b *testing.B) { bench(b, store.DatabaseConfig{}) })
	b.Run("postgres", func(b *testing.B) { bench(b, store.PostgreSQL(storetest.PostgresDSN(b))) })
}
