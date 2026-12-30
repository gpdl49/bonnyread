package managed

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/definitions"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/cardigann/feed"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/irc"
	"github.com/gpdl49/bonnyread/internal/platform/schedule"
)

// ircFeedKind validates the autobrr announce-definition feed (ACQ-046),
// whose tombstones live in a deprecated/ subdirectory.
var ircFeedKind = definitions.Kind{IsDefinition: irc.IsDefinition, Validate: irc.Validate, Nested: true}

// importIRCBaseline makes the embedded autobrr definitions the first set of
// the autobrr feed on first boot (OPN-002, ACQ-043). Fetched sets replace
// it through the normal update job.
func (app *Service) ImportIRCBaseline(ctx context.Context) error {
	baseline := irc.Baseline()
	files := make([]feed.File, 0, len(baseline))
	for _, f := range baseline {
		files = append(files, feed.File{Name: f.Name, Data: f.Data})
	}
	_, err := definitions.ImportBaseline(ctx, app.store, definitions.AutobrrFeed, irc.BaselineCommit, files, ircFeedKind)
	return err
}

// ircFeedSchedule checks the autobrr feed daily (ACQ-044). The job only
// downloads when the feed's pin differs from its active set, so on a fresh
// install the first run fetches the pinned commit and supersedes the
// baseline.
func IRCFeedSchedule() schedule.Def {
	return schedule.Def{Key: "definitions.update:" + definitions.AutobrrFeed, Kind: DefinitionsUpdateArgs{}.Kind(),
		Args: DefinitionsUpdateArgs{Feed: definitions.AutobrrFeed}, SpecKind: schedule.Interval,
		Spec: (24 * time.Hour).String(), JitterPct: 10, Overlap: schedule.Skip}
}
