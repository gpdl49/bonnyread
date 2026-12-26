package backlog

import (
	"cmp"
	"context"
	"hash/fnv"
	"math"
	"math/rand/v2"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/releaseparser/movie"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfile"
	"github.com/gpdl49/bonnyread/internal/store/ent/catalogfilelink"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/store/ent/entity"
	"github.com/gpdl49/bonnyread/internal/store/ent/searchledger"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrab"
	"github.com/gpdl49/bonnyread/internal/store/ent/tvpackgrabtarget"
	"github.com/gpdl49/bonnyread/internal/wanted"
)

// Recurrence guard of DLD-093 (OPN-012 defaults): three failed downloads of
// an (item, slot) within 24 h exclude it from automatic search for 7 days,
// or until the user acknowledges it.
const (
	RecurrenceLimit   = 3
	RecurrenceWindow  = 24 * time.Hour
	RecurrenceExclude = 7 * 24 * time.Hour
)

// AllReasons are the candidate reasons of DLD-113.
var AllReasons = []string{string(wanted.Missing), string(wanted.CutoffUnmet), string(wanted.FormatBelowCutoff)}

// Candidate is one wanted (item, slot) pair a rule may search.
type Candidate struct {
	wanted.Row
	// LastSearchedAt is the SearchLedger time, nil when never searched.
	LastSearchedAt *time.Time
	// Eligible is false when the pair was already searched in the rule's
	// current cycle (DLD-116).
	Eligible bool
}

// Exclusion counts the wanted pairs a rule did not take, by cause.
type Exclusion struct {
	Reason      int // none of the rule's reasons
	InFlight    int // a non-terminal download targets the pair
	Grace       int // within post_release_grace of release
	Recurrence  int // DLD-093 recurrence guard
	Filter      int // the rule's filter
	TotalWanted int
}

// Set is a rule's candidate set.
type Set struct {
	Candidates []Candidate
	Excluded   Exclusion
}

// Rule is the part of a BacklogRule that builds its candidate set.
type Rule struct {
	ID               int64
	MediaKind        string
	SlotDefinitionID string
	Reasons          []string
	Filter           *Node
	PostReleaseGrace time.Duration
	CycleStartedAt   time.Time
}

// FromEnt reads a stored rule.
func FromEnt(r *ent.BacklogRule) Rule {
	out := Rule{ID: r.ID, Reasons: r.Reasons, Filter: r.Filter, PostReleaseGrace: time.Duration(r.PostReleaseGraceS) * time.Second,
		CycleStartedAt: r.CycleStartedAt}
	if r.MediaKind != nil {
		out.MediaKind = string(*r.MediaKind)
	}
	if r.SlotDefinitionID != nil {
		out.SlotDefinitionID = *r.SlotDefinitionID
	}
	return out
}

// Candidates builds a rule's candidate set (DLD-113, DLD-114): the wanted
// pairs with one of the rule's reasons, no non-terminal download targeting
// them, past the post-release grace, not under the recurrence guard, and
// matching the filter. The same function backs the rule preview.
func Candidates(ctx context.Context, client *ent.Client, q *wanted.Queries, rule Rule, now time.Time) (Set, error) {
	var set Set
	ex := &set.Excluded
	busy, err := inFlight(ctx, client)
	if err != nil {
		return set, err
	}
	failures, err := failedDownloads(ctx, client, now)
	if err != nil {
		return set, err
	}
	reasons := rule.Reasons
	if len(reasons) == 0 {
		reasons = AllReasons
	}
	cursor := ""
	for {
		page, err := q.Wanted(ctx, wanted.Filter{MediaKind: rule.MediaKind, SlotDefinitionID: rule.SlotDefinitionID, Limit: 500, Cursor: cursor})
		if err != nil {
			return set, err
		}
		rows := make([]wanted.Row, 0, len(page.Items))
		for _, row := range page.Items {
			ex.TotalWanted++
			row.Reasons = slices.DeleteFunc(row.Reasons, func(r wanted.Reason) bool { return !slices.Contains(reasons, string(r)) })
			switch {
			case len(row.Reasons) == 0:
				ex.Reason++
			case busy.has(row):
				ex.InFlight++
			case withinGrace(row, rule.PostReleaseGrace, now):
				ex.Grace++
			default:
				rows = append(rows, row)
			}
		}
		ledgers, err := ledgersOf(ctx, client, rows)
		if err != nil {
			return set, err
		}
		for _, row := range rows {
			ledger := ledgers[pairKey{row.ItemID, row.SlotDefinitionID}]
			if recurring(failures, row, ledger, now) {
				ex.Recurrence++
				continue
			}
			c := Candidate{Row: row, Eligible: ledger == nil || ledger.LastSearchedAt.Before(rule.CycleStartedAt)}
			if ledger != nil {
				at := ledger.LastSearchedAt
				c.LastSearchedAt = &at
			}
			if rule.Filter != nil {
				values, err := valuesOf(ctx, client, c, Needs(rule.Filter))
				if err != nil {
					return set, err
				}
				if !Match(rule.Filter, values, now) {
					ex.Filter++
					continue
				}
			}
			set.Candidates = append(set.Candidates, c)
		}
		if cursor = page.NextCursor; cursor == "" {
			return set, nil
		}
	}
}

func withinGrace(row wanted.Row, grace time.Duration, now time.Time) bool {
	if grace <= 0 || !slices.Contains(row.Reasons, wanted.Missing) {
		return false
	}
	at := row.ReleaseAt
	if at == nil {
		at = row.ReleasedAt
	}
	return at != nil && now.Before(at.Add(grace))
}

type pairKey struct {
	item int64
	slot string
}

type busySet struct {
	slots map[int64]bool // item slot ids
	items map[int64]bool // movie downloads without an item slot
}

func (b busySet) has(row wanted.Row) bool {
	return b.slots[row.ItemSlotID] || (row.ItemKind == "movie" && b.items[row.ItemID])
}

var terminalDownload = []download.Phase{download.PhaseImported, download.PhaseFailed}

// inFlight collects the item slots a non-terminal download targets:
// the pending DownloadTargets of Downloads (D20; a download without
// targets holds its whole item) and TV pack grabs.
func inFlight(ctx context.Context, client *ent.Client) (busySet, error) {
	b := busySet{slots: map[int64]bool{}, items: map[int64]bool{}}
	downloads, err := client.Download.Query().Where(download.PhaseNotIn(terminalDownload...)).
		WithTargets().All(ctx)
	if err != nil {
		return b, err
	}
	for _, d := range downloads {
		if len(d.Edges.Targets) == 0 {
			b.items[d.ItemID] = true
		}
		for _, t := range d.Edges.Targets {
			if t.Outcome == downloadtarget.OutcomePending {
				b.slots[t.ItemSlotID] = true
			}
		}
	}
	packs, err := client.TVPackGrabTarget.Query().Where(tvpackgrabtarget.HasGrabWith(
		tvpackgrab.PhaseNotIn(tvpackgrab.PhaseImported, tvpackgrab.PhaseFailed))).All(ctx)
	if err != nil {
		return b, err
	}
	for _, t := range packs {
		b.slots[t.ItemSlotID] = true
	}
	return b, nil
}

type failureSet struct {
	slots map[int64][]time.Time
	items map[int64][]time.Time
}

// failedDownloads reads the failures that can still trigger or extend a
// recurrence exclusion (DLD-093). The count is a query over download rows,
// not a counter.
func failedDownloads(ctx context.Context, client *ent.Client, now time.Time) (failureSet, error) {
	f := failureSet{slots: map[int64][]time.Time{}, items: map[int64][]time.Time{}}
	since := now.Add(-RecurrenceExclude - RecurrenceWindow)
	rows, err := client.Download.Query().Where(download.PhaseEQ(download.PhaseFailed), download.FailedAtGTE(since)).
		WithTargets().All(ctx)
	if err != nil {
		return f, err
	}
	for _, d := range rows {
		slots := map[int64]bool{}
		for _, t := range d.Edges.Targets {
			slots[t.ItemSlotID] = true
		}
		for id := range slots {
			f.slots[id] = append(f.slots[id], *d.FailedAt)
		}
		if len(slots) == 0 {
			f.items[d.ItemID] = append(f.items[d.ItemID], *d.FailedAt)
		}
	}
	return f, nil
}

// recurring reports whether RecurrenceLimit failures fell within one
// RecurrenceWindow that ended less than RecurrenceExclude ago, ignoring
// failures before the user's acknowledgement.
func recurring(f failureSet, row wanted.Row, ledger *ent.SearchLedger, now time.Time) bool {
	times := slices.Clone(f.slots[row.ItemSlotID])
	if row.ItemKind == "movie" {
		times = append(times, f.items[row.ItemID]...)
	}
	if ledger != nil && ledger.RecurrenceAckAt != nil {
		times = slices.DeleteFunc(times, func(t time.Time) bool { return !t.After(*ledger.RecurrenceAckAt) })
	}
	slices.SortFunc(times, func(a, b time.Time) int { return a.Compare(b) })
	for i := 0; i+RecurrenceLimit-1 < len(times); i++ {
		last := times[i+RecurrenceLimit-1]
		if last.Sub(times[i]) <= RecurrenceWindow && now.Sub(last) < RecurrenceExclude {
			return true
		}
	}
	return false
}

func ledgersOf(ctx context.Context, client *ent.Client, rows []wanted.Row) (map[pairKey]*ent.SearchLedger, error) {
	out := map[pairKey]*ent.SearchLedger{}
	if len(rows) == 0 {
		return out, nil
	}
	items := make([]int64, 0, len(rows))
	for _, row := range rows {
		items = append(items, row.ItemID)
	}
	ledgers, err := client.SearchLedger.Query().Where(searchledger.ItemIDIn(items...)).All(ctx)
	for _, l := range ledgers {
		out[pairKey{l.ItemID, l.SlotDefinitionID}] = l
	}
	return out, err
}

// valuesOf reads a candidate's filter field values, loading files and the
// series row only when the filter needs them.
func valuesOf(ctx context.Context, client *ent.Client, c Candidate, needs map[string]bool) (Values, error) {
	v := Values{
		Strings: map[string]string{"media_kind": c.MediaKind, "slot": c.SlotDefinitionID, "item_kind": c.ItemKind,
			"title": c.ItemTitle, "coverage": c.Coverage},
		Sets:    map[string][]string{},
		Bools:   map[string]bool{"monitored": c.Monitored, "special": c.Special},
		Numbers: map[string]float64{"quality_profile": float64(c.QualityProfileID)},
		Dates:   map[string]time.Time{},
	}
	for _, r := range c.Reasons {
		v.Sets["reason"] = append(v.Sets["reason"], string(r))
	}
	if c.SeriesTitle != "" {
		v.Strings["series_title"] = c.SeriesTitle
	}
	if c.SeasonNumber != nil {
		v.Numbers["season_number"] = float64(*c.SeasonNumber)
	}
	if c.EpisodeNumber != nil {
		v.Numbers["episode_number"] = float64(*c.EpisodeNumber)
	}
	if c.ReleaseAt != nil {
		v.Numbers["year"] = float64(c.ReleaseAt.UTC().Year())
		v.Dates["release_date"] = *c.ReleaseAt
	}
	if c.LastSearchedAt != nil {
		v.Dates["last_searched"] = *c.LastSearchedAt
	}
	if needs["series_status"] && c.SeriesID != 0 {
		status, err := client.Entity.Query().Where(entity.IDEQ(c.SeriesID)).Select(entity.FieldStatus).String(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return v, err
		}
		if status != "" {
			v.Strings["series_status"] = status
		}
	}
	if needs["size"] || needs["quality"] || needs["release_group"] {
		files, err := client.CatalogFile.Query().Where(catalogfile.StateEQ(catalogfile.StatePresent),
			catalogfile.HasLinksWith(catalogfilelink.ItemSlotIDEQ(c.ItemSlotID))).All(ctx)
		if err != nil {
			return v, err
		}
		if len(files) > 0 {
			var size int64
			for _, f := range files {
				size += f.SizeBytes
				if f.Quality != "" && !slices.Contains(v.Sets["quality"], f.Quality) {
					v.Sets["quality"] = append(v.Sets["quality"], f.Quality)
				}
				if needs["release_group"] {
					name := strings.TrimSuffix(path.Base(f.Path), path.Ext(f.Path))
					if parsed, err := movie.Parse(name); err == nil && parsed.Attributes.Group != "" {
						v.Sets["release_group"] = append(v.Sets["release_group"], parsed.Attributes.Group)
					}
				}
			}
			v.Numbers["size"] = float64(size)
		}
	}
	return v, nil
}

// Needs lists the fields a filter tests.
func Needs(n *Node) map[string]bool {
	out := map[string]bool{}
	var walk func(*Node)
	walk = func(n *Node) {
		if n.Type == "rule" {
			out[n.Field] = true
		}
		for i := range n.Children {
			walk(&n.Children[i])
		}
	}
	if n != nil {
		walk(n)
	}
	return out
}

// Selector names (DLD-115).
const (
	BalancedWeighted  = "balanced_weighted"
	OldestSearchFirst = "oldest_search_first"
	NewestFirst       = "newest_first"
	LowestScore       = "lowest_score"
	Random            = "random"
)

// Select picks up to n eligible candidates with the rule's selector. seed
// makes random and weighted choices deterministic per run.
func Select(candidates []Candidate, selector string, n int, seed uint64, now time.Time) []Candidate {
	pool := slices.DeleteFunc(slices.Clone(candidates), func(c Candidate) bool { return !c.Eligible })
	if n <= 0 || len(pool) == 0 {
		return nil
	}
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	byID := func(a, b Candidate) int { return cmp.Compare(a.ItemSlotID, b.ItemSlotID) }
	never := func(c Candidate) time.Time {
		if c.LastSearchedAt == nil {
			return time.Time{}
		}
		return *c.LastSearchedAt
	}
	switch selector {
	case OldestSearchFirst:
		slices.SortStableFunc(pool, func(a, b Candidate) int {
			return cmp.Or(never(a).Compare(never(b)), byID(a, b))
		})
	case NewestFirst:
		released := func(c Candidate) time.Time {
			if c.ReleasedAt == nil {
				return time.Time{}
			}
			return *c.ReleasedAt
		}
		slices.SortStableFunc(pool, func(a, b Candidate) int { return cmp.Or(released(b).Compare(released(a)), byID(a, b)) })
	case LowestScore:
		// A pair without a file scores lowest; then the lowest stored
		// custom-format score, then the oldest search.
		score := func(c Candidate) float64 {
			if c.Score == nil {
				return math.Inf(-1)
			}
			return float64(*c.Score)
		}
		slices.SortStableFunc(pool, func(a, b Candidate) int {
			return cmp.Or(cmp.Compare(score(a), score(b)), never(a).Compare(never(b)), byID(a, b))
		})
	case Random:
		slices.SortFunc(pool, byID)
		rng.Shuffle(len(pool), func(i, j int) { pool[i], pool[j] = pool[j], pool[i] })
	default: // balanced_weighted
		// Weighted sampling without replacement (Efraimidis–Spirakis): the
		// longer since the last search, the likelier; missing pairs weigh
		// double, so upgrades still get turns.
		type keyed struct {
			c   Candidate
			key float64
		}
		slices.SortFunc(pool, byID)
		keys := make([]keyed, len(pool))
		for i, c := range pool {
			w := 31.0
			if c.LastSearchedAt != nil {
				w = 1 + min(now.Sub(*c.LastSearchedAt).Hours()/24, 30)
			}
			if slices.Contains(c.Reasons, wanted.Missing) {
				w *= 2
			}
			keys[i] = keyed{c, math.Pow(rng.Float64(), 1/w)}
		}
		slices.SortStableFunc(keys, func(a, b keyed) int { return cmp.Compare(b.key, a.key) })
		for i := range pool {
			pool[i] = keys[i].c
		}
	}
	return pool[:min(n, len(pool))]
}

// Seed derives the deterministic seed of one rule run.
func Seed(ruleID, cycle int64, at time.Time) uint64 {
	h := fnv.New64a()
	h.Write([]byte(strconv.FormatInt(ruleID, 10) + ":" + strconv.FormatInt(cycle, 10) + ":" + at.UTC().Truncate(time.Minute).Format(time.RFC3339)))
	return h.Sum64()
}

// Jitter is the deterministic per-rule offset added to a rule's interval
// (DLD-117): up to 10% of the interval, stable for a rule.
func Jitter(ruleID int64, interval time.Duration) time.Duration {
	h := fnv.New64a()
	h.Write([]byte("backlog:" + strconv.FormatInt(ruleID, 10)))
	span := int64(interval / 10)
	if span <= 0 {
		return 0
	}
	return time.Duration(int64(h.Sum64() % uint64(span)))
}
