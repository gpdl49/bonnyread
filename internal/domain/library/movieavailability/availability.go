// Package movieavailability derives a movie slot's minimum availability from
// its stored TMDb release dates and the library delay.
package movieavailability

import (
	"context"
	"encoding/json"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/tmdb"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/mediasettings"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

type Dates struct {
	Cinema, Digital, Physical *time.Time
}

// ReleaseDates reads the projection M1 already writes and retains during a
// terms purge. Prefer the earliest US date per type, then the earliest date
// worldwide. Limited and wide theatrical dates both count as cinema, and a
// TV release counts as digital. A movie with no dated release at all uses its
// main release date as the cinema date; otherwise it would wait for ever.
func ReleaseDates(doc json.RawMessage) Dates {
	var projection struct {
		Releases []tmdb.CountryReleases `json:"release_dates"`
		Main     string                 `json:"release_date"`
	}
	if json.Unmarshal(doc, &projection) != nil {
		return Dates{}
	}
	var us, worldwide Dates
	listed := false
	for _, country := range projection.Releases {
		for _, release := range country.ReleaseDates {
			at, err := time.Parse(time.RFC3339, release.ReleaseDate)
			if err != nil {
				at, err = time.Parse(time.DateOnly, release.ReleaseDate)
			}
			if err != nil || at.IsZero() {
				continue
			}
			listed = true
			date := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC)
			worldwide.add(release.Type, &date)
			if country.Country == "US" {
				us.add(release.Type, &date)
			}
		}
	}
	if main, err := time.Parse(time.DateOnly, projection.Main); err == nil && !listed {
		worldwide.Cinema = &main
	}
	return Dates{Cinema: prefer(us.Cinema, worldwide.Cinema), Digital: prefer(us.Digital, worldwide.Digital),
		Physical: prefer(us.Physical, worldwide.Physical)}
}

func (d *Dates) add(kind int, date *time.Time) {
	switch kind {
	case 2, 3:
		d.Cinema = earlier(d.Cinema, date)
	case 4, 6:
		d.Digital = earlier(d.Digital, date)
	case 5:
		d.Physical = earlier(d.Physical, date)
	}
}

func prefer(first, fallback *time.Time) *time.Time {
	if first == nil {
		return fallback
	}
	return first
}

func earlier(a, b *time.Time) *time.Time {
	if a == nil || b != nil && b.Before(*a) {
		return b
	}
	return a
}

type Status struct {
	Minimum   titleslot.MinimumAvailability
	Available bool
	On        *time.Time
}

// Evaluate stays on the original release-date rule for legacy slots until
// the first successful TMDb refresh populates their projection.
func Evaluate(movie *ent.Item, slot *ent.TitleSlot, delayDays int, now time.Time) Status {
	var minimum *titleslot.MinimumAvailability
	if slot != nil {
		minimum = slot.MinimumAvailability
	}
	return FromProjection(movie.TmdbMetadata, movie.ReleaseAt, minimum, delayDays, now)
}

// FromProjection evaluates availability from already loaded catalog fields.
func FromProjection(doc json.RawMessage, legacyRelease *time.Time, minimum *titleslot.MinimumAvailability, delayDays int, now time.Time) Status {
	result := Status{Minimum: titleslot.MinimumAvailabilityReleased}
	explicit := minimum != nil
	if explicit {
		result.Minimum = *minimum
	}
	var on *time.Time
	switch {
	case result.Minimum == titleslot.MinimumAvailabilityAnnounced:
		result.Available = true
		return result
	case !explicit && len(doc) == 0:
		if legacyRelease == nil {
			result.Available = true
			return result
		}
		d := legacyRelease.UTC()
		midnight := time.Date(d.Year(), d.Month(), d.Day(), 0, 0, 0, 0, time.UTC)
		on = &midnight
	default:
		dates := ReleaseDates(doc)
		if result.Minimum == titleslot.MinimumAvailabilityInCinemas {
			on = dates.Cinema
		} else {
			on = earlier(dates.Digital, dates.Physical)
			if on == nil && dates.Cinema != nil {
				estimate := dates.Cinema.AddDate(0, 0, 90)
				on = &estimate
			}
		}
	}
	if on != nil {
		due := on.AddDate(0, 0, delayDays)
		result.On, result.Available = &due, !now.Before(due)
	}
	return result
}

// WakeAt is the durable deferral time. An unknown date is woken by a
// metadata refresh or a policy change.
func (s Status) WakeAt() time.Time {
	if s.On != nil {
		return *s.On
	}
	return time.Date(9999, 1, 1, 0, 0, 0, 0, time.UTC)
}

func DelayDays(ctx context.Context, c *ent.Client) (int, error) {
	row, err := c.MediaSettings.Query().Where(mediasettings.MediaKindEQ(mediasettings.MediaKindMovie)).Only(ctx)
	if ent.IsNotFound(err) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return row.MovieAvailabilityDelayDays, nil
}

func ForItem(ctx context.Context, c *ent.Client, itemID, slotID int64, now time.Time) (Status, error) {
	movie, err := c.Item.Get(ctx, itemID)
	if err != nil {
		return Status{}, err
	}
	slot, err := c.TitleSlot.Get(ctx, slotID)
	if err != nil {
		return Status{}, err
	}
	delay, err := DelayDays(ctx, c)
	if err != nil {
		return Status{}, err
	}
	return Evaluate(movie, slot, delay, now), nil
}
