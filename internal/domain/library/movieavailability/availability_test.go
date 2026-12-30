package movieavailability

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

func TestMovieAvailabilityReleaseDatesAndFallback(t *testing.T) {
	doc := json.RawMessage(`{"release_dates":[
		{"iso_3166_1":"GB","release_dates":[{"type":3,"release_date":"2031-04-01"},{"type":4,"release_date":"2031-05-10"}]},
		{"iso_3166_1":"US","release_dates":[{"type":1,"release_date":"2031-03-01"},
		{"type":3,"release_date":"2031-04-05"},{"type":2,"release_date":"2031-04-04"},{"type":5,"release_date":"2031-05-12"}]}
	]}`)
	dates := ReleaseDates(doc)
	for _, tc := range []struct {
		date *time.Time
		want string
	}{{dates.Cinema, "2031-04-04"}, {dates.Digital, "2031-05-10"}, {dates.Physical, "2031-05-12"}} {
		if tc.date == nil || tc.date.Format(time.DateOnly) != tc.want {
			t.Fatalf("date = %v, want %s", tc.date, tc.want)
		}
	}
	start := time.Date(2031, 4, 4, 0, 0, 0, 0, time.UTC)
	legacy := &ent.Item{ReleaseAt: &start}
	if !Evaluate(legacy, nil, 0, start).Available {
		t.Fatal("upgrade changed the legacy date before refresh")
	}
	legacy.TmdbMetadata = json.RawMessage(`{"release_dates":[{"iso_3166_1":"US","release_dates":[{"type":3,"release_date":"2031-04-04"}]}]}`)
	status := Evaluate(legacy, nil, 2, start)
	if status.Available || status.On == nil || !status.On.Equal(start.AddDate(0, 0, 92)) {
		t.Fatalf("cinema fallback with delay = %+v", status)
	}
	legacy.TmdbMetadata = json.RawMessage(`{"release_dates":[]}`)
	unknown := Evaluate(legacy, &ent.TitleSlot{MinimumAvailability: new(titleslot.MinimumAvailabilityReleased)}, 0, start)
	if unknown.Available || unknown.On != nil {
		t.Fatalf("unknown date = %+v", unknown)
	}
	legacy.TmdbMetadata = json.RawMessage(`{"release_date":"2031-04-04","release_dates":[]}`)
	if status := Evaluate(legacy, nil, 0, start); status.On == nil || !status.On.Equal(start.AddDate(0, 0, 90)) {
		t.Fatalf("main release date only = %+v", status)
	}
	legacy.TmdbMetadata = json.RawMessage(`{"release_date":"2031-04-04","release_dates":[{"iso_3166_1":"FR","release_dates":[{"type":1,"release_date":"2031-04-04"}]}]}`)
	if status := Evaluate(legacy, nil, 0, start); status.On != nil || status.Available {
		t.Fatalf("premiere only = %+v", status)
	}
	legacy.TmdbMetadata = json.RawMessage(`{"release_dates":[{"iso_3166_1":"US","release_dates":[{"type":6,"release_date":"2031-04-04"}]}]}`)
	if status := Evaluate(legacy, nil, 0, start); !status.Available {
		t.Fatalf("TV release = %+v", status)
	}
}
