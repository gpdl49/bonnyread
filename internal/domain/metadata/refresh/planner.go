package refresh

import (
	"context"
	"errors"
	"fmt"
	"time"

	metadatarepo "github.com/gpdl49/bonnyread/internal/domain/metadata/repo"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

// Feed is one source's change feed (MET-070).
type Feed struct {
	Source metadata.SourceID
	// CursorKey allows separate feeds from the same provider.
	CursorKey string
	Feed      metadata.ChangeFeed
	// Kinds are polled in order. A change of a child kind (a TVDB episode)
	// marks the root of its series.
	Kinds []metadata.EntityKind
	// Namespaces are the ExternalID namespaces of the series ids that the
	// feed reports, for example "series" for TVDB and "tv" for TMDb.
	Namespaces []string
	// Window is how far back the feed can be read. An older or missing
	// cursor is not paged.
	Window time.Duration
	// Spread, when set, marks every root that depends on the source due
	// over 24 h when the cursor is too old (MET-071). Without it the
	// age-based policies cover the gap.
	Spread bool
	// WindowError is the feed's "window not readable" error, handled like an
	// expired cursor.
	WindowError error
}

// Overlap is how far before the cursor a poll starts (MET-070).
const Overlap = time.Hour

// SpreadWindow is the window of MET-071.
const SpreadWindow = 24 * time.Hour

// Planner polls the change feeds and marks refresh roots due.
type Planner struct {
	Store *store.Store
	Feeds []Feed
	// PollEvery is the least time between two polls of one feed.
	PollEvery time.Duration
	Now       func() time.Time
	Ready     func(context.Context, metadata.SourceID) (bool, error)
}

func (p *Planner) now() time.Time {
	if p.Now != nil {
		return p.Now().UTC()
	}
	return time.Now().UTC()
}

// Floors are the floors of every policy, keyed by name, for the store.
func Floors() map[string]time.Duration {
	return map[string]time.Duration{string(TVContinuing): Floor(TVContinuing)}
}

// PollResult says what one feed poll did.
type PollResult struct {
	Source metadata.SourceID
	// Outcome is ok, skipped (polled recently), spread (MET-071 fallback),
	// reset (cursor started, no paging), unavailable (no credential, a
	// cooldown or another error: the age-based policies stay in force).
	Outcome string
	Changes int
	Marked  int
	Err     error
}

// Poll polls every feed that is due. A failing feed does not stop the others.
func (p *Planner) Poll(ctx context.Context) []PollResult {
	results := make([]PollResult, 0, len(p.Feeds))
	for _, feed := range p.Feeds {
		result := p.poll(metadata.WithLane(ctx, metadata.LaneChange), feed)
		result.Source = feed.Source
		results = append(results, result)
	}
	return results
}

func (p *Planner) poll(ctx context.Context, feed Feed) PollResult {
	if p.Ready != nil {
		ready, err := p.Ready(ctx, feed.Source)
		if err != nil || !ready {
			return PollResult{Outcome: "unavailable", Err: err}
		}
	}
	source := feed.cursorKey()
	state, err := metadatarepo.New(p.Store).ChangeFeed(ctx, source)
	if err != nil {
		return PollResult{Outcome: "unavailable", Err: err}
	}
	start := p.now()
	if state.LastPolledAt != nil && start.Sub(*state.LastPolledAt) < p.PollEvery {
		return PollResult{Outcome: "skipped"}
	}
	expired := state.Cursor == nil || start.Sub(*state.Cursor) > feed.Window
	if expired {
		return p.restart(ctx, feed, state, start)
	}
	since := state.Cursor.Add(-Overlap)
	ids := map[string]bool{}
	changes := 0
	mergeHints := map[string]string{}
	for _, kind := range feed.Kinds {
		batch, err := feed.Feed.Changes(ctx, kind, since)
		if feed.WindowError != nil && errors.Is(err, feed.WindowError) {
			return p.restart(ctx, feed, state, start)
		}
		if err != nil {
			err = errors.Join(err, metadatarepo.New(p.Store).SetChangeFeed(ctx, source, nil, start))
			// An auth error means no active credential; a throttle means a
			// cooldown. Either way the cursor stays and age-based refresh
			// covers the source (MET-070).
			return PollResult{Outcome: "unavailable", Err: err}
		}
		changes += len(batch.Changes)
		for _, change := range batch.Changes {
			if id := changeRootID(change); id != "" {
				ids[id] = true
			}
			if change.MergedInto != nil && change.MergedInto.Kind == metadata.Series {
				ids[change.MergedInto.ID] = true
				if change.Ref.Source == "tvdb" && change.Ref.Kind == metadata.Series && change.Ref.ID != change.MergedInto.ID {
					mergeHints[change.Ref.ID] = change.MergedInto.ID
				}
			}
		}
	}
	values := make([]string, 0, len(ids))
	for id := range ids {
		values = append(values, id)
	}
	var marked int
	if feed.isMovie() {
		marked, err = metadatarepo.New(p.Store).MarkMovieRefreshDue(ctx, values, start)
	} else {
		marked, err = metadatarepo.New(p.Store).MarkRefreshDue(ctx, string(feed.Source), feed.Namespaces, values, start, Floors())
	}
	if err != nil {
		return PollResult{Outcome: "unavailable", Changes: changes, Err: err}
	}
	if err := metadatarepo.New(p.Store).RecordTVMergeHints(ctx, mergeHints); err != nil {
		return PollResult{Outcome: "unavailable", Changes: changes, Marked: marked, Err: err}
	}
	if err := metadatarepo.New(p.Store).SetChangeFeed(ctx, source, &start, start); err != nil {
		return PollResult{Outcome: "unavailable", Changes: changes, Marked: marked, Err: err}
	}
	return PollResult{Outcome: "ok", Changes: changes, Marked: marked}
}

// restart starts the cursor afresh. A feed that cannot be read back that far
// either spreads its dependent roots over a day (TMDb, MET-071) or leaves
// them to their age-based policies.
func (p *Planner) restart(ctx context.Context, feed Feed, state metadatarepo.ChangeFeedState, start time.Time) PollResult {
	result := PollResult{Outcome: "reset"}
	// A first poll has nothing to catch up on: every root got a schedule
	// when it was created.
	if feed.Spread && state.Cursor != nil {
		marked, err := metadatarepo.New(p.Store).SpreadRefreshDue(ctx, string(feed.Source), start, SpreadWindow)
		if err != nil {
			return PollResult{Outcome: "unavailable", Err: err}
		}
		result = PollResult{Outcome: "spread", Marked: marked}
	}
	if err := metadatarepo.New(p.Store).SetChangeFeed(ctx, feed.cursorKey(), &start, start); err != nil {
		return PollResult{Outcome: "unavailable", Err: fmt.Errorf("restart %s change feed: %w", feed.Source, err)}
	}
	return result
}

func (feed Feed) cursorKey() string {
	if feed.CursorKey != "" {
		return feed.CursorKey
	}
	return string(feed.Source)
}

func (feed Feed) isMovie() bool {
	return len(feed.Kinds) == 1 && feed.Kinds[0] == metadata.Movie
}

// changeRootID returns the movie or series a change belongs to.
func changeRootID(change metadata.Change) string {
	if change.Ref.Kind == metadata.Series || change.Ref.Kind == metadata.Movie {
		return change.Ref.ID
	}
	if change.Series != nil {
		return change.Series.ID
	}
	return ""
}
