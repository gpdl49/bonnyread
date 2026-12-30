package catalog

import (
	"github.com/gpdl49/bonnyread/internal/platform/store"

	"testing"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
	"github.com/gpdl49/bonnyread/internal/platform/store/storetest"
)

func eachTVAcquisitionEngine(t *testing.T, test func(*testing.T, store.DatabaseConfig)) {
	t.Run("sqlite", func(t *testing.T) { test(t, store.DatabaseConfig{}) })
	t.Run("postgres", func(t *testing.T) { test(t, store.PostgreSQL(storetest.PostgresDSN(t))) })
}

const (
	tvAcquisitionIndexer = "0190d3c0-0000-7000-8000-0000000000aa"
	tvAcquisitionRoot    = "tv-acquisition-root"
)

type tvAcquisitionFixture struct {
	*store.Store
	first, second *ent.ItemSlot
}

func openTVAcquisition(t *testing.T, config store.DatabaseConfig) tvAcquisitionFixture {
	t.Helper()
	ctx := t.Context()
	db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return seedTVAcquisition(t, db)
}

// seedTVAcquisition adds a series with two monitored episodes.
func seedTVAcquisition(t *testing.T, db *store.Store) tvAcquisitionFixture {
	t.Helper()
	ctx := t.Context()
	var series *ent.Entity
	if err := db.Transact(ctx, func(tx *store.Tx) (err error) {
		series, err = storetest.SeedTVSeries(t, ctx, tx.Catalog, storetest.TVSeriesFixture())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	const slotID = "tv-acquisition-hd"
	if err := db.Catalog.SlotDefinition.Create().SetID(slotID).SetName("TV Acquisition HD").
		SetMediaKind(slotdefinition.MediaKindTv).SetQualityFamily(slotdefinition.QualityFamilyVideo).
		SetScoreDomain("tv").SetDiscriminator("HD").Exec(ctx); err != nil {
		t.Fatal(err)
	}
	if err := db.Catalog.RootFolder.Create().SetID(tvAcquisitionRoot).SetPath("/fixtures/acquisition-tv").
		SetMarker(uuid.New()).SetMediaKind(rootfolder.MediaKindTv).SetSlotDefinitionID(slotID).Exec(ctx); err != nil {
		t.Fatal(err)
	}
	profile, err := db.Catalog.QualityProfile.Create().SetName("TV Acquisition HD").SetMediaKind(qualityprofile.MediaKindTv).
		SetItems([]model.QualityProfileItem{}).SetCutoff("fixture").Save(ctx)
	if err != nil {
		t.Fatal(err)
	}
	slot := func(tvdbID int64) (row *ent.ItemSlot) {
		episode, err := db.TVEpisodeByTVDBID(ctx, tvdbID)
		if err != nil {
			t.Fatal(err)
		}
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			// Upgrade tests seed schemas older than the intents table, so the
			// fixture records no Intent for the placement.
			row, err = storetest.SeedTVItemSlot(ctx, tx.Catalog, series.ID, episode.ID, profile.ID, tvAcquisitionRoot, slotID, "tvdb-900", false)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return row
	}
	return tvAcquisitionFixture{Store: db, first: slot(930), second: slot(931)}
}

// download creates a TV download row with its one target, bypassing the
// store's grab rules.
func (db tvAcquisitionFixture) download(t *testing.T, slot *ent.ItemSlot, key string) *ent.Download {
	t.Helper()
	ctx := t.Context()
	row := db.Catalog.Download.Create().SetID(uuid.NewString()).
		SetReleaseID("managed:" + tvAcquisitionIndexer + ":" + key).SetIndexerID(tvAcquisitionIndexer).
		SetReleaseTitle("The.Paper.Lighthouse.S01E01.1080p.WEB-DL").SetNzbURL("http://127.0.0.1/api?t=get&id=" + key).SaveX(ctx)
	db.Catalog.DownloadTarget.Create().SetDownloadID(row.ID).SetItemID(slot.ItemID).
		SetSlotDefinitionID(slot.SlotDefinitionID).SetItemSlotID(slot.ID).ExecX(ctx)
	return row
}
