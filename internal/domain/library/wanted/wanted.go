// Package wanted computes the library's derived queries (02-domain-model.md
// §2.12): missing, cutoff-unmet and availability. Nothing here is stored
// except ItemSlot.coverage, which import, rescan and merge maintain
// (DOM-061, DOM-087). Every read is keyed by (item, slot) (DOM-049).
package wanted

import (
	"context"
	"encoding/base64"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/library/movieavailability"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/episodeinfo"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/itemslot"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/predicate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/slotdefinition"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/title"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/titleslot"
)

// Reason says why an (item, slot) pair is wanted.
type Reason string

const (
	// Missing: monitored, released and not completely covered (DOM-088).
	Missing              Reason = "missing"
	AwaitingAvailability Reason = "awaiting_availability"
	// CutoffUnmet: a present file is below the profile's quality cutoff.
	CutoffUnmet Reason = "cutoff_unmet"
	// FormatBelowCutoff: a present file's custom-format score is below the
	// profile's cutoff score, per file (05-downloads.md DLD-113).
	FormatBelowCutoff Reason = "cf_below_cutoff"
)

// ErrCursor is returned for a cursor that another list or filter issued.
var ErrCursor = errors.New("wanted: cursor does not match this list")

// Row is one wanted (item, slot) pair with the library fields the API and
// the backlog filter read.
type Row struct {
	ItemSlotID       int64
	ItemID           int64
	TitleID          int64
	TitleSlotID      int64
	SlotDefinitionID string
	MediaKind        string
	ItemKind         string
	ItemTitle        string
	// ReleaseAt is the catalog release instant; ReleasedAt is when the item
	// became released by its kind's rule (null while unknown).
	ReleaseAt         *time.Time
	ReleasedAt        *time.Time
	MovieAvailability *movieavailability.Status
	Coverage          string
	Monitored         bool
	Special           bool
	QualityProfileID  int64
	// TV only.
	SeriesID       int64
	SeriesTitle    string
	SeasonNumber   *int
	EpisodeNumber  *int
	AbsoluteNumber *int
	AirDate        *string
	// Reasons is non-empty for every returned row.
	Reasons []Reason
	// Score is the lowest custom-format score of the present files of a
	// cutoff row (Cutoff.Score).
	Score *int

	releasedFlag    bool
	includeSpecials bool
}

// Cutoff is the cutoff state of an (item, slot) pair's present files.
type Cutoff struct {
	Quality bool // some file is below the quality cutoff
	Format  bool // some file's custom-format score is below the cutoff score
	// Score is the lowest custom-format score of the present files, nil
	// when there are none or no profile.
	Score *int
}

// CutoffFunc evaluates a completely covered pair against its slot's profile
// (04-evaluation.md EVL-065). The evaluation package owns upgradeable(); the
// app supplies it.
type CutoffFunc func(ctx context.Context, row Row) (Cutoff, error)

// CutoffBatch evaluates a bounded set of covered pairs, keyed by ItemSlot ID.
type CutoffBatch func(context.Context, []Row) (map[int64]Cutoff, error)

// Queries runs the derived queries.
type Queries struct {
	Client *ent.Client
	Now    func() time.Time
	// MovieAvailabilityDelay shifts movie availability
	// (library.movie_availability_delay_days, DOM-089, OPN-130).
	MovieAvailabilityDelay time.Duration
	// Cutoff is nil when no profile evaluation is wired; cutoff-unmet is
	// then empty.
	Cutoff CutoffBatch
}

// Filter narrows a list. The zero value lists every media kind and slot.
type Filter struct {
	MediaKind        string // tv, movie, …
	SlotDefinitionID string
	TitleID          int64
	// RootFolderIDs limits rows to TitleSlots under these roots, for a
	// principal scoped to library groups (IAM-060). Nil means every root;
	// an empty non-nil slice means none.
	RootFolderIDs []string
	Limit         int
	Cursor        string
}

// Page is one page of rows.
type Page struct {
	Items      []Row
	NextCursor string
}

func (q *Queries) now() time.Time {
	if q.Now != nil {
		return q.Now().UTC()
	}
	return time.Now().UTC()
}

// Released reports whether the row's item has reached its kind's release
// condition at now, and since when (DOM-088, DOM-089).
//
// Movie slot queries use movieavailability.Evaluate. The movie branch here
// retains the legacy release-date rule for callers without slot metadata.
func (q *Queries) Released(kind string, releaseAt *time.Time, runtimeMin *int, now time.Time) (bool, *time.Time) {
	switch kind {
	case string(item.KindEpisode):
		if releaseAt == nil {
			return false, nil
		}
		runtime := 0
		if runtimeMin != nil {
			runtime = *runtimeMin
		}
		at := releaseAt.Add(time.Duration(runtime) * time.Minute)
		return !at.After(now), &at
	case string(item.KindMovie):
		if releaseAt == nil {
			return true, nil
		}
		at := day(*releaseAt).Add(q.MovieAvailabilityDelay)
		return !at.After(now), &at
	default:
		if releaseAt == nil {
			return false, nil
		}
		at := day(*releaseAt)
		return !at.After(now), &at
	}
}

func day(t time.Time) time.Time {
	t = t.UTC()
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, time.UTC)
}

const (
	scopeMissing = "missing"
	scopeWaiting = "awaiting_availability"
	scopeCutoff  = "cutoff"
	scopeWanted  = "wanted"
	batchSize    = 200
)

// Missing lists the monitored, released pairs without complete coverage
// (DOM-088). Specials count only when the title includes them (DOM-053);
// a hand-monitored special on a title without include_specials is not
// missing (DOM-054). Held slots are excluded from automatic acquisition (DOM-083).
func (q *Queries) Missing(ctx context.Context, f Filter) (Page, error) {
	return q.list(ctx, f, scopeMissing, true, false)
}

// WaitingMovies lists monitored, incompletely covered movies whose
// minimum availability is still in the future or unknown.
func (q *Queries) WaitingMovies(ctx context.Context, f Filter) (Page, error) {
	f.MediaKind = "movie"
	return q.list(ctx, f, scopeWaiting, true, false)
}

// CutoffUnmet lists the monitored, completely covered pairs whose files are
// upgradeable under the slot's profile (DOM-088).
func (q *Queries) CutoffUnmet(ctx context.Context, f Filter) (Page, error) {
	return q.list(ctx, f, scopeCutoff, false, true)
}

// Wanted lists missing and cutoff-unmet pairs together, ordered by
// ItemSlot id; it is the backlog search queue's candidate source.
func (q *Queries) Wanted(ctx context.Context, f Filter) (Page, error) {
	return q.list(ctx, f, scopeWanted, true, true)
}

func (q *Queries) list(ctx context.Context, f Filter, scope string, missing, cutoff bool) (Page, error) {
	limit := f.Limit
	if limit < 1 || limit > 500 {
		limit = 50
	}
	key := scope + "\x00" + f.MediaKind + "\x00" + f.SlotDefinitionID + "\x00" + strconv.FormatInt(f.TitleID, 10) + "\x00"
	after, err := decodeCursor(f.Cursor, key)
	if err != nil {
		return Page{}, err
	}
	now := q.now()
	delay := int(q.MovieAvailabilityDelay / (24 * time.Hour))
	if f.MediaKind == "" || f.MediaKind == "movie" {
		days, err := movieavailability.DelayDays(ctx, q.Client)
		if err != nil {
			return Page{}, err
		}
		delay += days
	}
	page := Page{Items: []Row{}}
	if cutoff && !missing && q.Cutoff == nil {
		return page, nil
	}
	preds := []predicate.ItemSlot{itemslot.MonitoredEQ(true), itemslot.SearchHoldEQ(false), itemslot.HasTitleSlotWith(titleslot.MonitoredEQ(true)),
		itemslot.HasItemWith(item.CatalogStateEQ(item.CatalogStateComplete))}
	switch {
	case missing && !cutoff:
		preds = append(preds, itemslot.CoverageNEQ(itemslot.CoverageComplete))
	case cutoff && !missing:
		preds = append(preds, itemslot.CoverageEQ(itemslot.CoverageComplete))
	}
	if scope == scopeWaiting {
		preds = append(preds, itemslot.HasItemWith(item.KindEQ(item.KindMovie)))
	}
	if f.MediaKind != "" {
		preds = append(preds, itemslot.HasSlotDefinitionWith(slotdefinition.MediaKindEQ(slotdefinition.MediaKind(f.MediaKind))))
	}
	if f.SlotDefinitionID != "" {
		preds = append(preds, itemslot.SlotDefinitionIDEQ(f.SlotDefinitionID))
	}
	if f.TitleID != 0 {
		preds = append(preds, itemslot.HasTitleSlotWith(titleslot.TitleIDEQ(f.TitleID)))
	}
	if f.RootFolderIDs != nil {
		if len(f.RootFolderIDs) == 0 {
			return page, nil
		}
		preds = append(preds, itemslot.HasTitleSlotWith(titleslot.RootFolderIDIn(f.RootFolderIDs...)))
	}
	var last int64
	for {
		rows, err := q.Client.ItemSlot.Query().Where(append(preds, itemslot.IDGT(after))...).
			WithTitleSlot(func(ts *ent.TitleSlotQuery) { ts.WithTitle() }).
			WithSlotDefinition().
			WithItem(func(iq *ent.ItemQuery) {
				iq.WithEpisodeInfo(func(info *ent.EpisodeInfoQuery) {
					info.WithSeason(func(season *ent.EntityQuery) { season.WithParent() })
				})
			}).Order(itemslot.ByID()).Limit(batchSize).All(ctx)
		if err != nil {
			return Page{}, err
		}
		var evaluated, covered []Row
		for _, slot := range rows {
			after = slot.ID
			row, ok := q.row(slot, now, delay)
			if !ok {
				continue
			}
			if scope == scopeWaiting {
				if row.MovieAvailability != nil && !row.MovieAvailability.Available {
					row.Reasons = append(row.Reasons, AwaitingAvailability)
				}
			} else if missing && slot.Coverage != itemslot.CoverageComplete && row.missing() {
				row.Reasons = append(row.Reasons, Missing)
			}
			if cutoff && slot.Coverage == itemslot.CoverageComplete && q.Cutoff != nil &&
				(row.MovieAvailability == nil || row.MovieAvailability.Available) &&
				(row.ItemKind != string(item.KindEpisode) || row.missing()) {
				covered = append(covered, row)
			}
			evaluated = append(evaluated, row)
		}
		var states map[int64]Cutoff
		if len(covered) > 0 {
			states, err = q.Cutoff(ctx, covered)
			if err != nil {
				return Page{}, err
			}
		}
		for _, row := range evaluated {
			state := states[row.ItemSlotID]
			if state.Quality {
				row.Reasons = append(row.Reasons, CutoffUnmet)
			}
			if state.Format {
				row.Reasons = append(row.Reasons, FormatBelowCutoff)
			}
			row.Score = state.Score
			if len(row.Reasons) == 0 {
				continue
			}
			if len(page.Items) == limit {
				page.NextCursor = encodeCursor(key, last)
				return page, nil
			}
			page.Items = append(page.Items, row)
			last = row.ItemSlotID
		}
		if len(rows) < batchSize {
			return page, nil
		}
	}
}

// missing applies the release and specials parts of DOM-088 to a row whose
// monitoring and coverage already qualify.
func (r Row) missing() bool {
	return r.ReleasedAt != nil && r.releasedFlag && !(r.Special && !r.includeSpecials)
}

func (q *Queries) row(slot *ent.ItemSlot, now time.Time, delayDays int) (Row, bool) {
	it, ts := slot.Edges.Item, slot.Edges.TitleSlot
	if it == nil || ts == nil || ts.Edges.Title == nil {
		return Row{}, false
	}
	row := Row{ItemSlotID: slot.ID, ItemID: it.ID, TitleID: ts.TitleID, TitleSlotID: ts.ID,
		SlotDefinitionID: slot.SlotDefinitionID, MediaKind: string(ts.Edges.Title.MediaKind), ItemKind: string(it.Kind),
		ItemTitle: it.Title, ReleaseAt: it.ReleaseAt, Coverage: string(slot.Coverage), Monitored: slot.Monitored,
		QualityProfileID: ts.QualityProfileID, includeSpecials: ts.Edges.Title.IncludeSpecials}
	if info := it.Edges.EpisodeInfo; info != nil {
		season, episode := info.SeasonNumber, info.EpisodeNumber
		row.SeasonNumber, row.EpisodeNumber, row.AirDate = &season, &episode, info.AirDate
		row.AbsoluteNumber = info.AbsoluteNumber
		row.Special = season == 0
		if s := info.Edges.Season; s != nil && s.Edges.Parent != nil {
			row.SeriesID, row.SeriesTitle = s.Edges.Parent.ID, s.Edges.Parent.Title
		}
	}
	released, at := q.Released(string(it.Kind), it.ReleaseAt, it.RuntimeMin, now)
	if it.Kind == item.KindMovie {
		status := movieavailability.Evaluate(it, ts, delayDays, now)
		row.MovieAvailability = &status
		released, at = status.Available, status.On
	}
	row.releasedFlag = released
	if released {
		if at == nil {
			// Announced movie without a date: released since it was added.
			created := it.CreatedAt
			at = &created
		}
		row.ReleasedAt = at
	}
	return row, true
}

func encodeCursor(key string, id int64) string {
	return base64.RawURLEncoding.EncodeToString([]byte(key + strconv.FormatInt(id, 10)))
}

func decodeCursor(cursor, key string) (int64, error) {
	if cursor == "" {
		return 0, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	value, found := strings.CutPrefix(string(raw), key)
	id, parseErr := strconv.ParseInt(value, 10, 64)
	if err != nil || !found || parseErr != nil || id <= 0 {
		return 0, ErrCursor
	}
	return id, nil
}

// Status is an availability status (DOM-090).
type Status string

const (
	StatusNone     Status = "none"
	StatusPartial  Status = "partial"
	StatusCaughtUp Status = "caught_up"
	StatusComplete Status = "complete"
)

// Availability is the result of Availability(target, scope, slot).
type Availability struct {
	Total    int
	Released int
	Covered  int
	Status   Status
}

// Target names what availability is computed for: a series entity (TV,
// optionally scoped to season entities) or a movie item.
type Target struct {
	EntityID         int64
	ItemID           int64
	Scope            []int64 // season entity ids; empty = whole target
	SlotDefinitionID string
	// IncludeSpecials overrides the title's flag, as a request's
	// include_specials does (DOM-053). Nil uses the title's flag.
	IncludeSpecials *bool
}

// ErrTarget is returned for a target that names neither or both nodes.
var ErrTarget = errors.New("wanted: availability target must name exactly one entity or item")

// Availability computes {total, released, covered, status} (DOM-090).
// total counts the target's catalog members in scope, specials only with
// include_specials; covered counts their ItemSlots in the slot with
// coverage complete.
func (q *Queries) Availability(ctx context.Context, t Target) (Availability, error) {
	if (t.EntityID == 0) == (t.ItemID == 0) || t.SlotDefinitionID == "" {
		return Availability{}, ErrTarget
	}
	now := q.now()
	var members []*ent.Item
	var err error
	if t.ItemID != 0 {
		members, err = q.Client.Item.Query().Where(item.IDEQ(t.ItemID), item.CatalogStateNEQ(item.CatalogStateTombstoned)).All(ctx)
	} else {
		include := false
		if t.IncludeSpecials != nil {
			include = *t.IncludeSpecials
		} else {
			include, err = q.Client.Title.Query().Where(title.EntityIDEQ(t.EntityID)).Select(title.FieldIncludeSpecials).Bool(ctx)
			if ent.IsNotFound(err) {
				include, err = false, nil
			}
			if err != nil {
				return Availability{}, err
			}
		}
		seasons := []predicate.Entity{entity.ParentIDEQ(t.EntityID), entity.KindEQ(entity.KindSeason),
			entity.CatalogStateNEQ(entity.CatalogStateTombstoned)}
		if len(t.Scope) > 0 {
			seasons = append(seasons, entity.IDIn(t.Scope...))
		}
		if !include {
			seasons = append(seasons, entity.Or(entity.NumberIsNil(), entity.NumberNEQ(0)))
		}
		episodes := []predicate.Item{item.KindEQ(item.KindEpisode), item.CatalogStateNEQ(item.CatalogStateTombstoned),
			item.HasContainerWith(seasons...)}
		if !include {
			episodes = append(episodes, item.HasEpisodeInfoWith(episodeinfo.SeasonNumberNEQ(0)))
		}
		members, err = q.Client.Item.Query().Where(episodes...).All(ctx)
	}
	if err != nil {
		return Availability{}, err
	}
	var out Availability
	ids := make([]int64, 0, len(members))
	for _, m := range members {
		ids = append(ids, m.ID)
		out.Total++
		released, _ := q.Released(string(m.Kind), m.ReleaseAt, m.RuntimeMin, now)
		if m.Kind == item.KindMovie {
			ts, err := q.Client.TitleSlot.Query().Where(titleslot.SlotDefinitionIDEQ(t.SlotDefinitionID),
				titleslot.HasTitleWith(title.ItemIDEQ(m.ID))).Only(ctx)
			if err != nil && !ent.IsNotFound(err) {
				return Availability{}, err
			}
			delay, err := movieavailability.DelayDays(ctx, q.Client)
			if err != nil {
				return Availability{}, err
			}
			released = movieavailability.Evaluate(m, ts, delay+int(q.MovieAvailabilityDelay/(24*time.Hour)), now).Available
		}
		if released {
			out.Released++
		}
	}
	if len(ids) > 0 {
		if out.Covered, err = q.Client.ItemSlot.Query().Where(itemslot.ItemIDIn(ids...),
			itemslot.SlotDefinitionIDEQ(t.SlotDefinitionID), itemslot.CoverageEQ(itemslot.CoverageComplete)).Count(ctx); err != nil {
			return Availability{}, err
		}
	}
	out.Status = statusOf(out)
	return out, nil
}

func statusOf(a Availability) Status {
	switch {
	case a.Covered == 0:
		return StatusNone
	case a.Covered >= a.Total:
		return StatusComplete
	case a.Covered >= a.Released:
		return StatusCaughtUp
	default:
		return StatusPartial
	}
}
