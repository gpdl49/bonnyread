package store

import (
	"errors"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata" // Provide IANA rules in static builds without system zoneinfo.

	"golang.org/x/text/language"
)

// TVDBAiring carries the series-level fields needed to interpret an episode's
// local air date. Set StreamingZone to the IANA zone of the official streaming
// release when TVDB supplies a streaming time in that zone.
type TVDBAiring struct {
	OriginalCountry string
	AirsTime        string
	StreamingZone   string
}

func (airing TVDBAiring) releaseAt(aired *string) (*time.Time, error) {
	if aired == nil {
		return nil, nil
	}
	zone := airing.StreamingZone
	if zone == "" {
		region, err := language.ParseRegion(strings.ToUpper(strings.TrimSpace(airing.OriginalCountry)))
		if err == nil {
			zone = tvdbCountryZones[region.String()]
		}
		if zone == "" {
			return nil, errors.New("no TVDB air time zone for the original country")
		}
	}
	if zone == "Local" {
		return nil, errors.New("TVDB air time zone must be an IANA identifier")
	}
	location, err := time.LoadLocation(zone)
	if err != nil {
		return nil, fmt.Errorf("load TVDB air time zone: %w", err)
	}

	clock := strings.TrimSpace(airing.AirsTime)
	layout := time.DateOnly + " 15:04"
	if clock == "" {
		clock = "00:00"
	}
	if len(clock) == len(time.TimeOnly) {
		layout = time.DateOnly + " " + time.TimeOnly
	}
	stamp := *aired + " " + clock
	local, err := time.ParseInLocation(layout, stamp, location)
	if err != nil || local.Format(layout) != stamp {
		return nil, errors.New("invalid TVDB air date or local air time")
	}

	// During a backward transition one wall time can occur twice. Test the
	// offsets on both sides of the parsed zone period and take the earlier UTC.
	release := local.UTC()
	_, offset := local.Zone()
	start, end := local.ZoneBounds()
	for i, boundary := range []time.Time{start, end} {
		if boundary.IsZero() {
			continue
		}
		if i == 0 {
			boundary = boundary.Add(-time.Second)
		}
		_, adjacentOffset := boundary.In(location).Zone()
		candidate := local.UTC().Add(time.Duration(offset-adjacentOffset) * time.Second)
		if candidate.Before(release) && candidate.In(location).Format(layout) == stamp {
			release = candidate
		}
	}
	return &release, nil
}
