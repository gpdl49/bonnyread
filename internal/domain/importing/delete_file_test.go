package importing

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/library/monitoring"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func TestDeliberateFileDeletion(t *testing.T) {
	for _, engine := range []string{"sqlite", "postgres"} {
		t.Run(engine, func(t *testing.T) {
			for _, test := range []struct {
				name                   string
				unmonitor, searchAgain bool
				wantHold, wantMonitor  bool
			}{
				{name: "default", wantHold: true, wantMonitor: true},
				{name: "search again", searchAgain: true, wantMonitor: true},
				{name: "unmonitor", unmonitor: true},
			} {
				t.Run(test.name, func(t *testing.T) {
					ctx := t.Context()
					var config store.DatabaseConfig
					if engine == "postgres" {
						config = store.PostgreSQL(storetest.PostgresDSN(t))
					}
					db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
					if err != nil {
						t.Fatal(err)
					}
					defer db.Close()
					rootPath, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					root, err := os.OpenRoot(rootPath)
					if err != nil {
						t.Fatal(err)
					}
					defer root.Close()
					marker := uuid.New()
					if err := placement.CreateMarker(root, marker); err != nil {
						t.Fatal(err)
					}
					c := db.Catalog
					c.RootFolder.Create().SetID("delete-test").SetPath(rootPath).SetMarker(marker).SetMediaKind("tv").ExecX(ctx)
					bin, err := filepath.EvalSymlinks(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					c.RecycleBinSettings.Create().SetID(GlobalRecycleBin).SetPath(bin).SetUnmonitorOnDelete(test.unmonitor).ExecX(ctx)
					c.SlotDefinition.Create().SetID("delete-slot").SetName("Test").SetMediaKind("tv").SetQualityFamily("video").
						SetScoreDomain("tv").SetDiscriminator("test").ExecX(ctx)
					profile := c.QualityProfile.Create().SetName("Test TV").SetMediaKind("tv").SetItems([]model.QualityProfileItem{}).SetCutoff("test").SaveX(ctx)
					show := c.Entity.Create().SetKind("series").SetTitle("Show").SetCleanTitle("show").SetSortTitle("show").SaveX(ctx)
					owner := c.Title.Create().SetKind("series").SetMediaKind("tv").SetEntityID(show.ID).SetSeriesType("standard").SaveX(ctx)
					ts := c.TitleSlot.Create().SetTitleID(owner.ID).SetRootFolderID("delete-test").SetSlotDefinitionID("delete-slot").
						SetQualityProfileID(profile.ID).SetPath("show").SaveX(ctx)
					season := c.Entity.Create().SetKind("season").SetParentID(show.ID).SetNumber(1).
						SetTitle("Season 1").SetCleanTitle("season 1").SetSortTitle("season 1").SaveX(ctx)
					var slots []int64
					for n := 1; n <= 2; n++ {
						item := c.Item.Create().SetKind("episode").SetContainerID(season.ID).SetTitle("Episode").SetCleanTitle("episode").SetSortKey(float64(n)).SaveX(ctx)
						slot := c.ItemSlot.Create().SetItemID(item.ID).SetTitleSlotID(ts.ID).SetSlotDefinitionID("delete-slot").
							SetMonitored(true).SetCoverage(itemslot.CoverageComplete).SaveX(ctx)
						slots = append(slots, slot.ID)
					}
					addFile := func(name string, ids ...int64) *ent.CatalogFile {
						t.Helper()
						if err := root.WriteFile(name, []byte("video"), 0600); err != nil {
							t.Fatal(err)
						}
						file := c.CatalogFile.Create().SetRootFolderID("delete-test").SetTitleSlotID(ts.ID).SetPath(name).SetSizeBytes(5).SaveX(ctx)
						for _, id := range ids {
							c.CatalogFileLink.Create().SetFileID(file.ID).SetItemSlotID(id).ExecX(ctx)
						}
						return file
					}
					file := addFile("multi.mkv", slots...)
					addFile("alternate.mkv", slots[1])
					err = DeleteLibraryFile(ctx, db, file.ID, test.searchAgain, time.Now(), func(string, string) {},
						func(context.Context, *ent.Client, *ent.CatalogFile) error { return nil })
					if err != nil {
						t.Fatal(err)
					}
					first, other := c.ItemSlot.GetX(ctx, slots[0]), c.ItemSlot.GetX(ctx, slots[1])
					if first.Coverage != itemslot.CoverageNone || first.SearchHold != test.wantHold || first.Monitored != test.wantMonitor {
						t.Errorf("last-file slot: %+v", first)
					}
					if other.Coverage != itemslot.CoverageComplete || other.SearchHold || !other.Monitored {
						t.Errorf("slot with another file: %+v", other)
					}
					changes := c.Event.Query().Where(event.TypeEQ("item_slot.monitoring_changed")).CountX(ctx)
					if changes != 0 && !test.unmonitor || changes != 1 && test.unmonitor {
						t.Errorf("monitoring events = %d", changes)
					}
					entry := c.RecycleEntry.Query().OnlyX(ctx)
					if data, err := os.ReadFile(entry.BinPath); err != nil || string(data) != "video" {
						t.Fatalf("recycled bytes = %q, %v", data, err)
					}
					if _, err := root.Stat(file.Path); !os.IsNotExist(err) {
						t.Fatalf("removed file still exists: %v", err)
					}
					if err := db.Transact(ctx, func(tx *store.Tx) error { return monitoring.ClearSearchHold(ctx, tx, first.ID) }); err != nil {
						t.Fatal(err)
					}
					if got := c.ItemSlot.GetX(ctx, first.ID); got.SearchHold || got.Monitored != test.wantMonitor {
						t.Errorf("cleared slot: %+v", got)
					}
				})
			}
		})
	}
}
