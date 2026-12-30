package repo

import (
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

func TestTVDBAiringReleaseAt(t *testing.T) {
	for _, test := range []struct {
		name, date, want string
		airing           TVDBAiring
	}{
		{"US winter rolls into next UTC day", "2024-02-29", "2024-03-01T04:30:00Z", TVDBAiring{OriginalCountry: "usa", AirsTime: "23:30"}},
		{"US summer daylight saving", "2024-07-15", "2024-07-16T03:30:00Z", TVDBAiring{OriginalCountry: "US", AirsTime: "23:30"}},
		{"Canada uses Eastern", "2024-07-15", "2024-07-16T02:00:00Z", TVDBAiring{OriginalCountry: "CAN", AirsTime: "22:00"}},
		{"Australia uses Sydney", "2024-01-15", "2024-01-15T09:30:00Z", TVDBAiring{OriginalCountry: "AUS", AirsTime: "20:30"}},
		{"missing time uses Japan midnight", "2024-04-01", "2024-03-31T15:00:00Z", TVDBAiring{OriginalCountry: "jpn"}},
		{"streaming zone overrides country and retains seconds", "2024-07-15", "2024-07-15T07:00:10Z", TVDBAiring{OriginalCountry: "USA", AirsTime: "07:00:10", StreamingZone: "UTC"}},
		{"repeated wall time uses first occurrence", "2024-11-03", "2024-11-03T05:30:00Z", TVDBAiring{OriginalCountry: "USA", AirsTime: "01:30"}},
		{"European repeated wall time uses first occurrence", "2024-10-27", "2024-10-27T00:30:00Z", TVDBAiring{OriginalCountry: "DEU", AirsTime: "02:30"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := test.airing.ReleaseAt(&test.date)
			if err != nil || got == nil || got.Location() != time.UTC || got.Format(time.RFC3339) != test.want {
				t.Fatalf("releaseAt = %v, %v, want %s", got, err, test.want)
			}
		})
	}

	for _, test := range []struct {
		name, date string
		airing     TVDBAiring
	}{
		{"nonexistent wall time", "2024-03-10", TVDBAiring{OriginalCountry: "USA", AirsTime: "02:30"}},
		{"unknown country", "2024-03-10", TVDBAiring{OriginalCountry: "ZZZ"}},
		{"unmapped territory", "2024-03-10", TVDBAiring{OriginalCountry: "ATA"}},
		{"invalid streaming zone", "2024-03-10", TVDBAiring{StreamingZone: "Etc/Missing"}},
		{"host zone is forbidden", "2024-03-10", TVDBAiring{StreamingZone: "Local"}},
		{"invalid date", "2024-02-30", TVDBAiring{OriginalCountry: "GBR"}},
		{"invalid time", "2024-02-29", TVDBAiring{OriginalCountry: "GBR", AirsTime: "24:00"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got, err := test.airing.ReleaseAt(&test.date); err == nil || got != nil {
				t.Fatalf("releaseAt = %v, %v, want no instant and an error", got, err)
			}
		})
	}
	if got, err := (TVDBAiring{}).ReleaseAt(nil); got != nil || err != nil {
		t.Fatalf("null date = %v, %v, want null without an error", got, err)
	}
}

func TestTVDBCountryZonesLoad(t *testing.T) {
	for country, zone := range tvdbCountryZones {
		if _, err := time.LoadLocation(zone); err != nil {
			t.Errorf("%s: %s: %v", country, zone, err)
		}
	}
}

func TestCreateTVEpisodeFromAirSchedule(t *testing.T) {
	db := openTVTestStore(t)
	series := createTVTestSeries(t, db, 500)
	season := createTVTestSeason(t, db, series.ID, 501, 1)
	input := store.TVEpisodeInput{
		SeasonID: season.ID, TVDBID: 502, Title: "Evening dispatch", EpisodeNumber: 1,
		TVDBAiring: &TVDBAiring{OriginalCountry: "USA", AirsTime: "23:30"},
	}
	ctx := t.Context()
	if _, err := db.CreateTVEpisode(ctx, input); err != nil {
		t.Fatal(err)
	}
	undated, err := db.TVEpisodeByTVDBID(ctx, input.TVDBID)
	if err != nil {
		t.Fatal(err)
	}
	if undated.AirDate != nil || undated.Edges.Item.ReleaseAt != nil || undated.Edges.Item.ReleasePrecision != item.ReleasePrecisionUnknown {
		t.Fatalf("undated episode = %v, item = %v", undated, undated.Edges.Item)
	}

	day := "2024-07-15"
	input.AirDate, input.TVDBID, input.EpisodeNumber = &day, 503, 2
	if _, err := db.CreateTVEpisode(ctx, input); err != nil {
		t.Fatal(err)
	}
	dated, err := db.TVEpisodeByTVDBID(ctx, input.TVDBID)
	if err != nil {
		t.Fatal(err)
	}
	broadcast := dated.Edges.Item
	if dated.AirDate == nil || *dated.AirDate != day || broadcast.ReleaseAt == nil ||
		broadcast.ReleaseAt.Format(time.RFC3339) != "2024-07-16T03:30:00Z" || broadcast.ReleasePrecision != item.ReleasePrecisionInstant {
		t.Fatalf("dated episode = %v, item = %v", dated, broadcast)
	}
}
