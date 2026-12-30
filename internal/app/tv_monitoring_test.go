package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"

	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/event"
)

func TestTVMonitoringAndWanted(t *testing.T) {
	checkPlatformEngines(t, checkTVMonitoringAndWanted)
}

func checkTVMonitoringAndWanted(t *testing.T, database store.DatabaseConfig) {
	h := openIdentityApp(t, func(config *Config) {
		config.Database = database
		config.TVLibraryDir = filepath.Join(filepath.Dir(config.LibraryDir), "television")
		if err := os.Mkdir(config.TVLibraryDir, 0700); err != nil {
			t.Fatal(err)
		}
	})
	ctx := t.Context()
	owner := cookieCredential(h.login())
	aired := "2021-01-03"
	future := "2099-02-06"
	series, _, err := tvcatalog.IngestTVSeries(ctx, h.core.store, model.TVCatalogSeries{
		TVDBID: 101, Title: "Quiet Harbor", Airing: metadatarepo.TVDBAiring{OriginalCountry: "US", AirsTime: "20:00"},
		Seasons: []model.TVCatalogSeason{{TVDBID: 201, Number: 1, Episodes: []model.TVCatalogEpisode{
			{TVDBID: 301, Title: "Pilot", Number: 1, AirDate: &aired},
			{TVDBID: 302, Title: "Future episode", Number: 2, AirDate: &future},
		}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	seriesURL := "/api/v1/tv/series/" + strconv.FormatInt(series.ID, 10)
	get := func(path string) *gen.TVSeriesDetails {
		t.Helper()
		w := h.send(http.MethodGet, path, "", owner)
		h.expect(w, http.StatusOK, "")
		body := decode[gen.TVSeriesDetails](t, w)
		return &body
	}
	put := func(id string, monitored bool) gen.TVEpisode {
		t.Helper()
		w := h.send(http.MethodPut, seriesURL+"/episodes/"+id+"/monitoring", fmt.Sprintf(`{"monitored":%t}`, monitored), owner)
		h.expect(w, http.StatusOK, "")
		return decode[gen.TVEpisode](t, w)
	}
	wanted := func() []gen.TVWantedEpisode {
		t.Helper()
		w := h.send(http.MethodGet, "/api/v1/tv/wanted", "", owner)
		h.expect(w, http.StatusOK, "")
		return decode[gen.TVWantedPage](t, w).Items
	}
	detail := get(seriesURL)
	if !detail.MonitoringConfigured || len(detail.Seasons) != 1 || len(detail.Seasons[0].Episodes) != 2 {
		t.Fatalf("unexpected TV series details: %+v", detail)
	}
	pilot := detail.Seasons[0].Episodes[0]
	if got := put(pilot.Id, true); !got.Monitored || !got.Wanted {
		t.Fatalf("aired episode was not wanted: %+v", got)
	}
	put(pilot.Id, true)
	if got := put(detail.Seasons[0].Episodes[1].Id, true); !got.Monitored || got.Wanted {
		t.Fatalf("unaired episode was marked wanted: %+v", got)
	}
	if rows := wanted(); len(rows) != 1 || rows[0].Episode.Id != pilot.Id || rows[0].SeriesTitle != "Quiet Harbor" {
		t.Fatalf("unexpected wanted list: %+v", rows)
	}
	// The cross-kind missing list and availability read the same query
	// (DOM-088, DOM-090).
	w := h.send(http.MethodGet, "/api/v1/wanted/missing?mediaKind=tv", "", owner)
	h.expect(w, http.StatusOK, "")
	if rows := decode[gen.WantedPage](t, w).Items; len(rows) != 1 || rows[0].ItemId != pilot.Id ||
		rows[0].Reasons[0] != gen.WantedReasonMissing || rows[0].SeriesTitle == nil || *rows[0].SeriesTitle != "Quiet Harbor" ||
		rows[0].Slot != tv.MonitoringSlotID || rows[0].MediaKind != gen.WantedMediaTV {
		t.Fatalf("unexpected missing list: %+v", rows)
	}
	w = h.send(http.MethodGet, "/api/v1/wanted/missing?mediaKind=movie", "", owner)
	h.expect(w, http.StatusOK, "")
	if rows := decode[gen.WantedPage](t, w).Items; len(rows) != 0 {
		t.Fatalf("movie missing list = %+v", rows)
	}
	w = h.send(http.MethodGet, "/api/v1/wanted/cutoff-unmet?mediaKind=tv", "", owner)
	h.expect(w, http.StatusOK, "")
	w = h.send(http.MethodGet, "/api/v1/wanted/missing?mediaKind=tv&cursor=bm9wZQ", "", owner)
	h.expect(w, http.StatusBadRequest, "cursor_mismatch")
	w = h.send(http.MethodGet, "/api/v1/library/availability?slot="+tv.MonitoringSlotID+"&seriesId="+strconv.FormatInt(series.ID, 10), "", owner)
	h.expect(w, http.StatusOK, "")
	if got := decode[gen.Availability](t, w); got != (gen.Availability{Total: 2, Released: 1, Covered: 0, Status: gen.AvailabilityNone}) {
		t.Fatalf("availability = %+v", got)
	}
	w = h.send(http.MethodGet, "/api/v1/library/availability?slot="+tv.MonitoringSlotID, "", owner)
	h.expect(w, http.StatusUnprocessableEntity, "validation_failed")
	w = h.send(http.MethodGet, "/api/v1/library/availability?slot="+tv.MonitoringSlotID+"&seriesId=999999", "", owner)
	h.expect(w, http.StatusNotFound, "not_found")
	h.reopen()
	if rows := wanted(); len(rows) != 1 || !rows[0].Episode.Monitored {
		t.Fatalf("monitoring did not survive restart: %+v", rows)
	}
	if got := put(pilot.Id, false); got.Monitored || got.Wanted {
		t.Fatalf("unmonitored episode is still wanted: %+v", got)
	}
	if rows := wanted(); len(rows) != 0 {
		t.Fatalf("unmonitored episode is still listed: %+v", rows)
	}
	events, err := h.core.store.Catalog.Event.Query().Where(event.TypeEQ("item_slot.monitoring_changed")).Count(ctx)
	if err != nil || events != 3 {
		t.Fatalf("monitoring emitted %d events, want 3: %v", events, err)
	}
}

func TestTVMonitoringRootRejectsOverlap(t *testing.T) {
	h := openIdentityApp(t, nil)
	if err := h.core.tvMonitoringRoot().SetupMonitoringRoot(t.Context(), h.config.LibraryDir); err == nil {
		t.Fatal("TV setup accepted the managed movie directory")
	}
	count, err := h.core.store.Catalog.RootFolder.Query().Count(t.Context())
	if err != nil || count != 1 {
		t.Fatalf("failed setup affected root folders: count %d, error %v", count, err)
	}
}
