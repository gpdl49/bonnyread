package catalog

import (
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/seriesinfo"

	"github.com/google/uuid"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/intent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/qualityprofile"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/rootfolder"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func titleIntents(t *testing.T, db *store.Store, owner *ent.Title) []*ent.Intent {
	t.Helper()
	var rows []*ent.Intent
	if err := db.Transact(t.Context(), func(tx *store.Tx) (err error) {
		rows, err = TitleIntents(t.Context(), tx, owner)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return rows
}

// Every TV add path records an Intent for the Title it creates (DOM-052,
// DOM-065): a manual placement in its slot, a series type choice and a bare
// Title in the default TV slot. A placement made for a user request leaves the
// Intent to the request.
func TestTVAddPathsRecordIntents(t *testing.T) {
	eachTVAcquisitionEngine(t, func(t *testing.T, config store.DatabaseConfig) {
		ctx := t.Context()
		db, err := store.OpenConfigured(ctx, t.TempDir(), config, store.BackupOptions{})
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		c := db.Catalog

		// No TV slot yet: a series type choice still creates its Title.
		early := createTVTestSeries(t, db, 860)
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			_, err := tx.SetTVSeriesType(ctx, early.ID, title.SeriesTypeDaily)
			return err
		}); err != nil {
			t.Fatal(err)
		}

		const slotID, rootID = "tv-intent-hd", "tv-intent-root"
		c.SlotDefinition.Create().SetID(slotID).SetName("TV Intent HD").SetMediaKind(slotdefinition.MediaKindTv).
			SetQualityFamily(slotdefinition.QualityFamilyVideo).SetScoreDomain("tv").SetDiscriminator("HD").ExecX(ctx)
		c.RootFolder.Create().SetID(rootID).SetPath("/fixtures/intent-tv").SetMarker(uuid.New()).
			SetMediaKind(rootfolder.MediaKindTv).ExecX(ctx)
		profile := c.QualityProfile.Create().SetName("TV Intent").SetMediaKind(qualityprofile.MediaKindTv).
			SetItems([]model.QualityProfileItem{}).SetCutoff("fixture").SaveX(ctx)

		manual, requested, typed := createTVTestSeries(t, db, 861), createTVTestSeries(t, db, 862), createTVTestSeries(t, db, 863)
		place := func(seriesID int64, recorded bool) *ent.Title {
			t.Helper()
			var ts *ent.TitleSlot
			if err := db.Transact(ctx, func(tx *store.Tx) (err error) {
				ts, err = tx.EnsureTVMonitoringTitleSlot(ctx, store.TVMonitoringInput{SeriesID: seriesID, SlotDefinitionID: slotID,
					RootFolderID: rootID, QualityProfileID: profile.ID, Path: "Show", IntentRecorded: recorded, RequestedBy: ""})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			return c.Title.GetX(ctx, ts.TitleID)
		}
		manualTitle := place(manual.ID, false)
		place(manual.ID, false) // reusing the placement records nothing new
		if rows := titleIntents(t, db, manualTitle); len(rows) != 1 || rows[0].Origin != intent.OriginManual ||
			rows[0].SlotDefinitionID != slotID || rows[0].Status != intent.StatusApproved || rows[0].FulfilledAt == nil {
			t.Errorf("manual placement intents = %+v", rows)
		}
		if rows := titleIntents(t, db, place(requested.ID, true)); len(rows) != 0 {
			t.Errorf("request placement intents = %+v", rows)
		}
		if err := db.Transact(ctx, func(tx *store.Tx) error {
			_, err := tx.SetTVSeriesType(ctx, typed.ID, title.SeriesTypeAnime)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		typedTitle := c.Title.Query().Where(title.EntityIDEQ(typed.ID)).OnlyX(ctx)
		if rows := titleIntents(t, db, typedTitle); len(rows) != 1 || rows[0].Origin != intent.OriginManual || rows[0].SlotDefinitionID != slotID {
			t.Errorf("series type intents = %+v", rows)
		}
		bare, err := db.CreateTVTitle(ctx, store.TVTitleInput{SeriesID: createTVTestSeries(t, db, 864).ID})
		if err != nil {
			t.Fatal(err)
		}
		if rows := titleIntents(t, db, bare); len(rows) != 1 || rows[0].Origin != intent.OriginManual {
			t.Errorf("bare title intents = %+v", rows)
		}

		earlyTitle := c.Title.Query().Where(title.EntityIDEQ(early.ID)).OnlyX(ctx)
		requestedTitle := c.Title.Query().Where(title.EntityIDEQ(requested.ID)).OnlyX(ctx)
		ids, err := TitlesWithoutActiveIntent(ctx, db)
		if err != nil || len(ids) != 2 || ids[0] != earlyTitle.ID || ids[1] != requestedTitle.ID {
			t.Errorf("titles without an active intent = %v %v, want [%d %d]", ids, err, earlyTitle.ID, requestedTitle.ID)
		}
	})
}

func createTVTestSeries(t *testing.T, db *store.Store, tvdbID int64) *ent.Entity {
	t.Helper()
	row, err := db.CreateTVSeries(t.Context(), store.TVSeriesInput{
		TVDBID: tvdbID, Title: "Signal Station", SuggestedSeriesType: seriesinfo.SuggestedSeriesTypeDaily,
		OriginalLanguage: "en", Status: entity.StatusContinuing,
	})
	if err != nil {
		t.Fatal(err)
	}
	return row
}
