package store

import (
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func TestCatalogIdentityPopulatedUpgrade(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		db, closeDB := openBeforeVersion(t, config, state, "20261231200300")
		now := time.Now().UTC()
		for _, statement := range []string{
			`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title,catalog_state)
				VALUES (100,?,?,'series','Fixture','Fixture','fixture','complete')`,
			`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title,catalog_state,parent_id,number)
				VALUES (101,?,?,'season','Season 1','Season 1','season 1','complete',100,1)`,
			`INSERT INTO entities (id,created_at,updated_at,kind,title,sort_title,clean_title,catalog_state,parent_id,number)
				VALUES (102,?,?,'season','Season 2','Season 2','season 2','tombstoned',100,2)`,
			`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,sort_key,catalog_state,container_id)
				VALUES (201,?,?,'episode','Old pilot','old pilot',1,'tombstoned',101)`,
			`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,sort_key,catalog_state,container_id)
				VALUES (202,?,?,'episode','New pilot','new pilot',2,'complete',101)`,
			`INSERT INTO episode_infos (id,created_at,updated_at,season_id,season_number,episode_number)
				VALUES (201,?,?,101,1,1)`,
			`INSERT INTO episode_infos (id,created_at,updated_at,season_id,season_number,episode_number)
				VALUES (202,?,?,101,1,2)`,
		} {
			if _, err := db.ExecContext(ctx, Bind(config.IsPostgres(), statement), now, now); err != nil {
				closeDB()
				t.Fatal(err)
			}
		}
		if err := closeDB(); err != nil {
			t.Fatal(err)
		}
		upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		c := upgraded.Catalog
		if old := c.EpisodeInfo.GetX(ctx, 201); !old.ProviderDeleted || old.EpisodeNumber != 1 {
			t.Fatalf("existing tombstone changed its displayed numbering: %+v", old)
		}
		c.EpisodeInfo.UpdateOneID(202).SetEpisodeNumber(1).ExecX(ctx)
		if err := c.EpisodeInfo.UpdateOneID(201).SetProviderDeleted(false).Exec(ctx); !ent.IsConstraintError(err) {
			t.Fatalf("the canonical position admitted two active episodes: %v", err)
		}
		newSeason := c.Entity.Create().SetKind("season").SetParentID(100).SetNumber(2).SetTitle("Replacement season").
			SetSortTitle("Replacement season").SetCleanTitle("replacement season").SetCatalogState("complete").SaveX(ctx)
		season, err := upgraded.TVSeason(ctx, 100, 2)
		if err != nil || season.ID != newSeason.ID {
			t.Fatalf("season number resolves to the tombstone: %+v, %v", season, err)
		}
	})
}
