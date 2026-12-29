// Package simulate ranks releases under a quality profile for the profile
// testing API (07-profiles.md PRF-092, PRF-093). It calls the evaluation
// engine's pure evaluate function and ranks with the EVL-081 comparers; it
// never re-implements a decision.
package simulate

import (
	"context"
	"errors"
	"regexp"
	"slices"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/rank"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
)

// ErrDomain reports a score domain simulation does not support.
var ErrDomain = errors.New("simulation supports the movie and tv domains")

// Cutoff positions of a release quality against the profile cutoff.
const (
	CutoffBelow    = "below"
	CutoffAt       = "at"
	CutoffAbove    = "above"
	CutoffUnlisted = "unlisted"
)

// Row is one simulated release.
type Row struct {
	// Index is the release's position in the input.
	Index    int
	Title    string
	Decision evaluate.Decision
	// Rank is 1 for the best accepted release and 0 for a rejected one.
	Rank int
	// LostTo is the index of the winner and LostOn the first rank key that
	// differs from it; LostTo is -1 for the winner and rejected releases.
	LostTo int
	LostOn rank.Name
	// QualityRank is the quality's item index (worst first), -1 when the
	// profile does not list it.
	QualityRank    int
	CutoffPosition string
}

// Run evaluates every release and ranks the accepted ones. With a target
// every release is evaluated against it (a library item's holders, size
// definitions and blocklist). Without one each release is evaluated as if
// it were for the title it names: a movie by its parsed title and year, a
// TV release by its series, season and episodes, every episode aired,
// monitored and empty.
func Run(ctx context.Context, engine releaseparser.Engine, c *evaluate.Compiled, domain string, releases []evaluate.Release, target *evaluate.Target,
	opt evaluate.Options) ([]Row, error) {
	keys := rank.MovieKeys
	switch domain {
	case "movie":
	case "tv":
		keys = rank.TVKeys
	default:
		return nil, ErrDomain
	}
	rows := make([]Row, len(releases))
	var accepted []int
	var rankKeys []rank.Key
	for i, release := range releases {
		// The index is the release id, so the rank tie-break and LostTo
		// name input positions.
		release.ID = strconv.Itoa(i)
		t := evaluate.Target{}
		if target != nil {
			t = *target
		} else {
			t = Identity(engine, domain, release.Title)
		}
		d := c.Evaluate(ctx, release, t, opt)
		row := Row{Index: i, Title: release.Title, Decision: d, LostTo: -1, QualityRank: c.QualityIndex(d.Quality.Quality)}
		switch {
		case row.QualityRank < 0:
			row.CutoffPosition = CutoffUnlisted
		case row.QualityRank < c.CutoffIndex():
			row.CutoffPosition = CutoffBelow
		case row.QualityRank == c.CutoffIndex():
			row.CutoffPosition = CutoffAt
		default:
			row.CutoffPosition = CutoffAbove
		}
		rows[i] = row
		if d.Verdict == evaluate.Accept {
			accepted = append(accepted, i)
			rankKeys = append(rankKeys, d.Key)
		}
	}
	for _, p := range rank.Order(rankKeys, keys) {
		row := &rows[accepted[p.Index]]
		row.Rank = p.Rank
		if p.LostTo != "" {
			row.LostTo, _ = strconv.Atoi(p.LostTo)
			row.LostOn = p.Key
		}
	}
	return rows, nil
}

var episodeCoordinate = regexp.MustCompile(`[Ss][0-9]+[Ee][0-9]+`)

// Identity returns a target that a release names itself: the movie it
// parses to, or the TV episode, episodes or season it covers. A title the
// parser cannot place gets an empty target and is rejected at matching, as
// evaluation would reject it.
func Identity(engine releaseparser.Engine, domain, title string) evaluate.Target {
	target := evaluate.Target{Monitored: true}
	if domain != "tv" {
		if parsed, err := engine.ParseMovie(title); err == nil {
			target.MovieTitle, target.MovieYear = parsed.Title, parsed.Year
		}
		return target
	}
	parsed, err := engine.ParseTV(title)
	if err != nil || parsed.Title == "" || len(parsed.Seasons) != 1 {
		return target
	}
	season := parsed.Seasons[0]
	if len(parsed.Episodes) == 1 && !parsed.FullSeason && episodeCoordinate.MatchString(title) {
		target.Episode = &evaluate.EpisodeTarget{SeriesTitle: parsed.Title, Season: season, Episode: parsed.Episodes[0]}
		return target
	}
	episodes := slices.Clone(parsed.Episodes)
	if len(episodes) == 0 {
		episodes = []int{1} // a season pack covers the whole (unknown) season
	}
	s := &evaluate.SeasonTarget{SeriesTitle: parsed.Title, Season: season}
	for _, e := range episodes {
		s.Episodes = append(s.Episodes, evaluate.SeasonEpisode{Episode: e, Monitored: true, Aired: true})
	}
	target.Season = s
	return target
}

// Move is one release's rank under two profiles.
type Move struct {
	Index int
	Title string
	// RankA and RankB are 0 when that profile rejects the release.
	RankA, RankB int
}

// Delta is RankA minus RankB: positive when b ranks the release higher.
// ok is false unless both profiles accept it.
func (m Move) Delta() (int, bool) {
	if m.RankA == 0 || m.RankB == 0 {
		return 0, false
	}
	return m.RankA - m.RankB, true
}

// Compare pairs two simulations of the same releases.
func Compare(a, b []Row) []Move {
	moves := make([]Move, len(a))
	for i := range a {
		moves[i] = Move{Index: a[i].Index, Title: a[i].Title, RankA: a[i].Rank}
		if i < len(b) {
			moves[i].RankB = b[i].Rank
		}
	}
	return moves
}
