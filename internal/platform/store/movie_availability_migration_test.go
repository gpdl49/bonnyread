package store

import (
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

func TestMovieAvailabilityPopulatedUpgrade(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config DatabaseConfig) {
		ctx, state := t.Context(), t.TempDir()
		db, closeDB := openBeforeVersion(t, config, state, "20261231200200")
		now := time.Now().UTC()
		for _, q := range []string{
			`INSERT INTO slot_definitions (id,created_at,updated_at,media_kind,name,quality_family,score_domain,discriminator) VALUES ('availability-hd',?,?,'movie','Fixture HD','video','movie','HD')`,
			`INSERT INTO items (id,created_at,updated_at,kind,title,clean_title,release_precision,sort_key,catalog_state) VALUES (500,?,?,'movie','Old Movie','old movie','unknown',0,'complete')`,
			`INSERT INTO titles (id,created_at,updated_at,kind,media_kind,item_id) VALUES (400,?,?,'movie','movie',500)`,
			`INSERT INTO media_settings (created_at,updated_at,media_kind,propers_repacks) VALUES (?,?,'movie','do_not_upgrade')`,
		} {
			if _, err := db.ExecContext(ctx, Bind(config.IsPostgres(), q), now, now); err != nil {
				closeDB()
				t.Fatal(err)
			}
		}
		if _, err := db.ExecContext(ctx, Bind(config.IsPostgres(), `INSERT INTO root_folders (id,path,media_kind,marker,created_at)
			VALUES ('availability-root','/fixture/movies','movie','00000000-0000-4000-8000-000000000001',?)`), now); err != nil {
			closeDB()
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, Bind(config.IsPostgres(), `INSERT INTO title_slots (id,created_at,updated_at,path,quality_profile_id,title_id,slot_definition_id,root_folder_id)
			VALUES (410,?,?,'Old Movie',1,400,'availability-hd','availability-root')`), now, now); err != nil {
			closeDB()
			t.Fatal(err)
		}
		if err := closeDB(); err != nil {
			t.Fatal(err)
		}

		upgraded, err := OpenConfigured(ctx, state, config, BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer upgraded.Close()
		slot := upgraded.Catalog.TitleSlot.GetX(ctx, 410)
		if slot.MinimumAvailability != nil || slot.Path != "Old Movie" {
			t.Fatalf("existing slot changed: %+v", slot)
		}
		settings := upgraded.Catalog.MediaSettings.Query().Where(mediasettings.MediaKindEQ(mediasettings.MediaKindMovie)).OnlyX(ctx)
		if settings.MovieAvailabilityDelayDays != 0 || settings.PropersRepacks != mediasettings.PropersRepacksDoNotUpgrade {
			t.Fatalf("existing settings changed: %+v", settings)
		}
		slot.Update().SetMinimumAvailability(titleslot.MinimumAvailabilityInCinemas).ExecX(ctx)
		settings.Update().SetMovieAvailabilityDelayDays(2).ExecX(ctx)
	})
}
