package evaluate

import (
	"context"
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
)

// Codes of EVL-057 and EVL-071 for releases that cover several episodes.
const (
	FullSeasonNotAired Code = "FullSeasonNotAired"
	PackBelowThreshold Code = "PackBelowThreshold"
)

// PackPolicyKind is the season pack acceptance policy of EVL-071.
type PackPolicyKind string

const (
	// PackAll requires every episode of the season to be upgradable. It is
	// the default.
	PackAll PackPolicyKind = "all"
	// PackAny requires at least one upgradable episode.
	PackAny PackPolicyKind = "any"
	// PackThreshold requires at least Threshold percent of the episodes.
	PackThreshold PackPolicyKind = "threshold"
)

// PackPolicy decides whether a full season pack is worth grabbing.
type PackPolicy struct {
	// Kind is empty for PackAll.
	Kind PackPolicyKind
	// Threshold is the percentage (1 to 100) for PackThreshold.
	Threshold int
	// BeforeAired allows a pack before every episode has aired (EVL-057).
	BeforeAired bool
}

// SeasonEpisode is one standard episode of the season in the snapshot,
// with its slot state.
type SeasonEpisode struct {
	Title      string
	Episode    int
	SlotID     int64
	Monitored  bool
	Aired      bool
	Incumbents []Incumbent
}

// SeasonTarget selects the multi-episode and full season releases of one
// standard season. Single episodes use EpisodeTarget, which stays strict.
type SeasonTarget struct {
	SeriesTitle string
	SeriesYear  int
	// Aliases are explicitly approved alternate names for the same series.
	Aliases []string
	Season  int
	// Episodes is the season's complete list of standard episodes. Every
	// episode a release names must be in it, and a season pack covers all
	// of it. An empty list, duplicate numbers or non-positive numbers make
	// every release unmatched.
	Episodes []SeasonEpisode
	Pack     PackPolicy
	// GrabTargets limits revalidation to the gains of an already selected
	// pack. Its full payload still has to match the season footprint.
	GrabTargets     map[int]bool
	DropUnavailable bool
	Importing       bool
}

// covered is the episode set one release maps to.
type covered struct {
	full     bool
	episodes []SeasonEpisode
}

func (c covered) numbers() []int {
	numbers := make([]int, len(c.episodes))
	for i, e := range c.episodes {
		numbers[i] = e.Episode
	}
	return numbers
}

func validSeason(target SeasonTarget) bool {
	if target.Season <= 0 || len(target.Episodes) == 0 {
		return false
	}
	seen := make(map[int]bool, len(target.Episodes))
	for _, e := range target.Episodes {
		if e.Episode <= 0 || seen[e.Episode] {
			return false
		}
		seen[e.Episode] = true
	}
	return true
}

// matchSeason maps the release to an exact set of the target's episodes.
// Anything it cannot map exactly is a match-stage rejection.
func (r *run) matchSeason(title string, target SeasonTarget) (releaseparser.TVReleaseFacts, covered) {
	params := map[string]any{"seriesTitle": target.SeriesTitle, "season": target.Season}
	fail := func(reason string) (releaseparser.TVReleaseFacts, covered) {
		params["reason"] = reason
		r.add(StageMatch, r.matchCode(), Fail, params)
		return releaseparser.TVReleaseFacts{}, covered{}
	}
	if !validSeason(target) {
		return fail("season_snapshot")
	}
	var coverage releaseparser.Coverage
	matched := false
	for _, name := range append([]string{target.SeriesTitle}, target.Aliases...) {
		if coverage, _, matched = r.c.engine.MatchTVCoverage(title, name, target.SeriesYear); matched {
			break
		}
	}
	if !matched {
		return fail("identity")
	}
	if coverage.Season != target.Season {
		return fail("season")
	}

	result := covered{full: coverage.FullSeason}
	if coverage.FullSeason {
		result.episodes = slices.Clone(target.Episodes)
		slices.SortFunc(result.episodes, func(a, b SeasonEpisode) int { return a.Episode - b.Episode })
	} else {
		for _, n := range coverage.Episodes {
			i := slices.IndexFunc(target.Episodes, func(e SeasonEpisode) bool { return e.Episode == n })
			if i < 0 {
				params["episodes"] = coverage.Episodes
				return fail("unknown_episode")
			}
			result.episodes = append(result.episodes, target.Episodes[i])
		}
	}
	params["episodes"] = result.numbers()
	params["fullSeason"] = result.full

	parsed, err := timedTVParse(r.c.engine, title)
	if err != nil {
		r.unparseable("tv")
		return releaseparser.TVReleaseFacts{}, covered{}
	}
	r.intake(parsed.Attributes)
	if r.rejected {
		return releaseparser.TVReleaseFacts{}, covered{}
	}
	r.add(StageMatch, r.matchCode(), Pass, params)
	return parsed, result
}

// seasonGates are the stage 3 item gates that depend on the covered
// episodes (EVL-057).
func (r *run) seasonGates(target SeasonTarget, c covered) {
	if r.opt.Mode != Interactive {
		var unmonitored []int
		for _, e := range c.episodes {
			if !e.Monitored {
				unmonitored = append(unmonitored, e.Episode)
			}
		}
		var params map[string]any
		if unmonitored != nil {
			params = map[string]any{"episodes": unmonitored}
		}
		r.check(StageItem, NotMonitored, unmonitored != nil, params)
	}
	if c.full && !target.Pack.BeforeAired {
		var unaired []int
		for _, e := range c.episodes {
			if !e.Aired {
				unaired = append(unaired, e.Episode)
			}
		}
		var params map[string]any
		if unaired != nil {
			params = map[string]any{"episodes": unaired}
		}
		r.check(StageItem, FullSeasonNotAired, unaired != nil, params)
	}
}

// seasonIncumbents is stage 5b for several episodes. A multi-episode
// release must beat every holder of every episode (EVL-072). A full pack
// is accepted under the pack policy, and its gain is the upgradable
// episodes (EVL-071). It returns the gain.
func (c *Compiled) seasonIncumbents(ctx context.Context, r *run, d *Decision, target SeasonTarget, cov covered, opt Options) []int {
	var gain, blocked []int
	d.GainRefusals = make(map[int]Code)
	for _, e := range cov.episodes {
		if target.GrabTargets != nil && !target.GrabTargets[e.Episode] {
			continue
		}
		upgradable := true
		for _, holder := range e.Incumbents {
			code, params := c.beat(ctx, holder, *d, opt)
			if code == "" {
				continue
			}
			upgradable = false
			if d.GainRefusals[e.Episode] == "" {
				d.GainRefusals[e.Episode] = code
			}
			if !cov.full && !target.DropUnavailable {
				params["episode"] = e.Episode
				r.add(StageIncumbent, code, Fail, params)
			}
		}
		if !upgradable {
			blocked = append(blocked, e.Episode)
			continue
		}
		gain = append(gain, e.Episode)
	}

	// Removing an episode can make another episode's retirement unsafe.
	for {
		slots := make(map[int64]bool, len(gain))
		for _, ep := range cov.episodes {
			if slices.Contains(gain, ep.Episode) {
				slots[ep.SlotID] = true
			}
		}
		n := len(gain)
		for _, ep := range cov.episodes {
			if !slices.Contains(gain, ep.Episode) {
				continue
			}
			for _, holder := range ep.Incumbents {
				if holder.Kind != File || !slices.ContainsFunc(holder.LinkedSlots, func(id int64) bool { return !slots[id] }) {
					continue
				}
				d.GainRefusals[ep.Episode] = SameItems
				gain = slices.DeleteFunc(gain, func(number int) bool { return number == ep.Episode })
				blocked = append(blocked, ep.Episode)
				if !target.Importing {
					outcome := UnknownState
					if !cov.full && !target.DropUnavailable {
						outcome = Fail
					}
					r.add(StageIncumbent, SameItems, outcome, map[string]any{"episode": ep.Episode, "id": holder.ID})
				}
				break
			}
		}
		if len(gain) == n {
			break
		}
	}
	if target.Importing {
		return gain
	}

	if target.GrabTargets != nil {
		if len(gain) == 0 || !target.DropUnavailable && len(blocked) != 0 {
			r.add(StageIncumbent, PackBelowThreshold, Fail, nil)
			return nil
		}
	} else if cov.full {
		policy := target.Pack
		if policy.Kind == "" {
			policy.Kind = PackAll
		}
		total := len(cov.episodes)
		params := map[string]any{"upgradable": len(gain), "total": total, "policy": string(policy.Kind)}
		var accepted bool
		switch policy.Kind {
		case PackAll:
			accepted = len(gain) == total
		case PackAny:
			accepted = len(gain) > 0
		case PackThreshold:
			params["threshold"] = policy.Threshold
			accepted = policy.Threshold > 0 && policy.Threshold <= 100 && len(gain) > 0 && len(gain)*100 >= policy.Threshold*total
		}
		if blocked != nil {
			params["notUpgradable"] = blocked
		}
		r.check(StageIncumbent, PackBelowThreshold, !accepted, params)
		if !accepted {
			return nil
		}
	} else if blocked != nil {
		return nil
	}

	holders := 0
	for _, ep := range cov.episodes {
		if slices.Contains(gain, ep.Episode) {
			holders += len(ep.Incumbents)
		}
	}
	params := map[string]any{"episodes": gain}
	if holders == 0 {
		r.add(StageIncumbent, Fill, Pass, params)
	} else {
		params["incumbents"] = holders
		r.add(StageIncumbent, Upgrade, Pass, params)
	}
	return gain
}
