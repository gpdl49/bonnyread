// Package rank holds the precomputed rank keys of accepted candidates and the
// one comparer that orders them (EVL-081, EVL-082). Keys are values, so a
// stored key ranks releases that were evaluated in different batches.
package rank

import (
	"cmp"
	"math"
	"slices"
	"time"
)

// Name names one key of the comparer. Explanations cite the first key that
// differs from the winner (EVL-100).
type Name string

const (
	Quality         Name = "quality"
	Revision        Name = "revision"
	Score           Name = "score"
	Protocol        Name = "protocol"
	Coverage        Name = "coverage"
	FirstItem       Name = "first_item"
	IndexerFlags    Name = "indexer_flags"
	IndexerPriority Name = "indexer_priority"
	Peers           Name = "peers"
	Age             Name = "age"
	Size            Name = "size"
	ReleaseID       Name = "release_id"
)

// MovieKeys is the movie display order, including the release-id tie-break.
var MovieKeys = []Name{Quality, Revision, Score, Protocol, IndexerPriority, IndexerFlags, Peers, Age, Size, ReleaseID}

// TVKeys is the EVL-081 TV comparer. Release IDs break ties only after
// comparing the whole rank vector in selection (EVL-085).
var TVKeys = []Name{Quality, Revision, Score, Protocol, Coverage, FirstItem, IndexerPriority, IndexerFlags, Peers, Age, Size}

// Key is a candidate's precomputed rank tuple. Larger values rank better,
// except IndexerPriority, FirstEpisode and ReleaseID, where lower is better.
type Key struct {
	QualityIndex int `json:"qualityIndex"`
	// RevisionReal and RevisionVersion are zero when the propers policy is
	// DoNotPrefer (EVL-070).
	RevisionReal     int    `json:"revisionReal"`
	RevisionVersion  int    `json:"revisionVersion"`
	Score            int    `json:"score"`
	Preferred        bool   `json:"preferredProtocol"`
	FullSeason       bool   `json:"fullSeason,omitempty"`
	CoverageCount    int    `json:"coverageCount,omitempty"` // negative for standard TV, positive for anime
	FirstEpisode     int    `json:"firstEpisode,omitempty"`
	IndexerFlagScore int    `json:"indexerFlagScore,omitempty"`
	IndexerPriority  int    `json:"indexerPriority"`
	Torrent          bool   `json:"torrent"`
	Seeders          int    `json:"seeders"`
	Peers            int    `json:"peers"`
	AgeBucket        int    `json:"ageBucket"`
	SizeBucket       int64  `json:"sizeBucket"`
	ReleaseID        string `json:"releaseId"`
}

// Release carries the per-release inputs of the comparer.
type Release struct {
	ID               string
	FullSeason       bool
	EpisodeCount     int
	FirstEpisode     int
	Anime            bool
	IndexerFlagScore int // zero when flag preference is disabled
	Torrent          bool
	PreferTorrent    bool
	IndexerPriority  int
	Seeders          int // -1 when unknown
	Leechers         int // -1 when unknown
	PublishedAt      time.Time
	Size             int64   // 0 when unknown
	PreferredSize    float64 // bytes; 0 when unset
}

// Build precomputes the key (EVL-082). qualityIndex is the profile item
// index of the release's quality, so qualities in one group are equal.
func Build(release Release, qualityIndex, revisionReal, revisionVersion, score int, now time.Time) Key {
	key := Key{
		QualityIndex: qualityIndex, RevisionReal: revisionReal, RevisionVersion: revisionVersion,
		Score: score, Preferred: release.Torrent == release.PreferTorrent,
		IndexerPriority: release.IndexerPriority, Torrent: release.Torrent, ReleaseID: release.ID,
		FullSeason: release.FullSeason, CoverageCount: release.EpisodeCount,
		FirstEpisode: release.FirstEpisode, IndexerFlagScore: release.IndexerFlagScore,
	}
	// Standard releases prefer fewer episodes. Anime releases prefer more.
	if !release.Anime {
		key.CoverageCount = -key.CoverageCount
	}
	if release.Torrent {
		// Sonarr ComparePeersIfTorrent: round(log10) of seeders, then of peers.
		key.Seeders = logBucket(release.Seeders)
		peers := -1
		if release.Seeders >= 0 || release.Leechers >= 0 {
			peers = max(release.Seeders, 0) + max(release.Leechers, 0)
		}
		key.Peers = logBucket(peers)
	} else {
		key.AgeBucket = ageBucket(release.PublishedAt, now)
	}
	// Rank in 200 MB steps (EVL-081). Unknown size ranks last.
	const step = 200 << 20
	switch {
	case release.Size <= 0:
		key.SizeBucket = math.MinInt64
	case release.PreferredSize > 0:
		key.SizeBucket = -int64(math.Round(math.Abs(float64(release.Size)-release.PreferredSize) / step))
	default:
		key.SizeBucket = int64(math.Round(float64(release.Size) / step))
	}
	return key
}

func logBucket(n int) int {
	if n <= 0 {
		return 0
	}
	return int(math.Round(math.Log10(float64(n))))
}

// ageBucket is Sonarr CompareAgeIfUsenet: under an hour, a day, a week, then
// -round(log10(days)). Newer is better. An unknown date ranks last.
func ageBucket(published, now time.Time) int {
	if published.IsZero() {
		return math.MinInt32
	}
	age := now.Sub(published)
	switch {
	case age < time.Hour:
		return 1000
	case age <= 24*time.Hour:
		return 100
	case age <= 7*24*time.Hour:
		return 10
	}
	return -int(math.Round(math.Log10(age.Hours() / 24)))
}

// Compare orders a and b by keys. It returns a positive number when a ranks
// better, and the first key that differs; ties return 0 and "".
func Compare(a, b Key, keys []Name) (int, Name) {
	for _, name := range keys {
		var c int
		switch name {
		case Quality:
			c = cmp.Compare(a.QualityIndex, b.QualityIndex)
		case Revision:
			if c = cmp.Compare(a.RevisionReal, b.RevisionReal); c == 0 {
				c = cmp.Compare(a.RevisionVersion, b.RevisionVersion)
			}
		case Score:
			c = cmp.Compare(a.Score, b.Score)
		case Protocol:
			c = compareBool(a.Preferred, b.Preferred)
		case Coverage:
			if c = compareBool(a.FullSeason, b.FullSeason); c == 0 {
				c = cmp.Compare(a.CoverageCount, b.CoverageCount)
			}
		case FirstItem:
			c = cmp.Compare(b.FirstEpisode, a.FirstEpisode)
		case IndexerFlags:
			c = cmp.Compare(a.IndexerFlagScore, b.IndexerFlagScore)
		case IndexerPriority:
			c = cmp.Compare(b.IndexerPriority, a.IndexerPriority)
		case Peers:
			if a.Torrent && b.Torrent {
				if c = cmp.Compare(a.Seeders, b.Seeders); c == 0 {
					c = cmp.Compare(a.Peers, b.Peers)
				}
			}
		case Age:
			if !a.Torrent && !b.Torrent {
				c = cmp.Compare(a.AgeBucket, b.AgeBucket)
			}
		case Size:
			c = cmp.Compare(a.SizeBucket, b.SizeBucket)
		case ReleaseID:
			c = cmp.Compare(b.ReleaseID, a.ReleaseID)
		}
		if c != 0 {
			return c, name
		}
	}
	return 0, ""
}

func compareBool(a, b bool) int {
	switch {
	case a == b:
		return 0
	case a:
		return 1
	default:
		return -1
	}
}

// Placement is one accepted candidate's position after ranking.
type Placement struct {
	// Index is the candidate's index in the input.
	Index int
	// Rank is 1 for the winner.
	Rank int
	// LostTo and Key name the winner and the first key that differs from
	// it; both are empty for the winner (EVL-100).
	LostTo string
	Key    Name
}

// Order ranks keys best first. With a single slot and a single movie every
// accepted candidate covers the same Item, so coverage-aware selection
// (EVL-085) reduces to this order: the winner is selected and the rest are
// superseded by it.
func Order(keys []Key, names []Name) []Placement {
	order := make([]int, len(keys))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return compareBestFirst(keys[a], keys[b], names) })
	placements := make([]Placement, len(order))
	for position, index := range order {
		placement := Placement{Index: index, Rank: position + 1}
		if position > 0 {
			winner := keys[order[0]]
			_, placement.Key = Compare(winner, keys[index], names)
			if placement.Key == "" && winner.ReleaseID != keys[index].ReleaseID {
				placement.Key = ReleaseID
			}
			placement.LostTo = winner.ReleaseID
		}
		placements[position] = placement
	}
	return placements
}

// compareBestFirst orders candidates for display and search traversal.
func compareBestFirst(a, b Key, names []Name) int {
	if result, _ := Compare(a, b, names); result != 0 {
		return -result
	}
	return cmp.Compare(a.ReleaseID, b.ReleaseID)
}
