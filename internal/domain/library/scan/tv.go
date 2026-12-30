package libraryscan

import (
	"cmp"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"path"
	"slices"
	"strings"
)

// Series is a TV title placement (TitleSlot) in the scanned root. A TV
// scan treats the series folder as the item folder of IMP-079: new videos
// inside it are matched to its episodes, and videos outside every series
// folder are library-import proposals (IMP-084).
type Series struct {
	TitleSlotID int64
	// Folder is the root-relative series folder (TitleSlot.path).
	Folder string
	// Type is the Title's series_type: standard, daily or anime.
	Type     string
	Episodes []Episode
}

// Episode is one episode of a Series and its ItemSlot in the placement,
// if any.
type Episode struct {
	ItemID int64
	// ItemSlotID is 0 when the episode has no ItemSlot in the placement
	// yet: a link creates an unmonitored one.
	ItemSlotID int64
	Season     int
	Number     int
	Absolute   int    // 0 when unknown
	AirDate    string // YYYY-MM-DD, "" when unknown
	// Covered reports a present file linked to the episode.
	Covered bool
}

// TVLinkEpisode is an episode a new TV file is auto-accepted for.
type TVLinkEpisode struct {
	ItemID     int64
	ItemSlotID int64
}

// seriesFor returns the series whose folder holds name: the longest
// matching folder, so nested placements resolve to the innermost one.
func seriesFor(series []Series, name string) *Series {
	var best *Series
	for i := range series {
		folder := series[i].Folder
		if folder == "" || folder == "." || !strings.HasPrefix(name, folder+"/") {
			continue
		}
		if best == nil || len(folder) > len(best.Folder) {
			best = &series[i]
		}
	}
	return best
}

// proposalFolder is the folder a video outside every series folder is
// proposed under: its top-level folder, which by convention is a series
// folder, or "." for a file directly in the root.
func proposalFolder(name string) string {
	top, _, nested := strings.Cut(name, "/")
	if !nested {
		return "."
	}
	return top
}

// IdentifyEpisodes returns the episodes of s that a video path names, by
// the series type's numbering (IMP-097): an air date for a daily series,
// absolute numbers (else season and episode) for anime, and a season with
// episodes otherwise. It returns nil unless every named episode exists in
// s exactly once. relative is the path inside the series folder, with the
// series folder name as its first component when known, so the parser can
// use it as context.
func IdentifyEpisodes(engine releaseparser.Engine, s *Series, relative string) []Episode {
	release, err := engine.ParseTVPath(relative)
	if err != nil {
		return nil
	}
	find := func(match func(Episode) bool) (Episode, bool) {
		var found []Episode
		for _, episode := range s.Episodes {
			if match(episode) {
				found = append(found, episode)
			}
		}
		if len(found) != 1 {
			return Episode{}, false
		}
		return found[0], true
	}
	var out []Episode
	collect := func(match func(Episode) bool) bool {
		episode, ok := find(match)
		if !ok {
			out = nil
			return false
		}
		out = append(out, episode)
		return true
	}
	switch {
	case s.Type == "daily" && release.AirDate != "":
		var aired []Episode
		for _, episode := range s.Episodes {
			if episode.AirDate == release.AirDate {
				aired = append(aired, episode)
			}
		}
		slices.SortFunc(aired, func(a, b Episode) int {
			return cmp.Or(cmp.Compare(a.Season, b.Season), cmp.Compare(a.Number, b.Number))
		})
		numbers := make([]releaseparser.TVEpisodeNumber, len(aired))
		for i, episode := range aired {
			numbers[i] = releaseparser.TVEpisodeNumber{Season: episode.Season, Episode: episode.Number}
		}
		if part, err := releaseparser.ResolveTVAirDatePart(numbers, release.AirDatePart); err == nil {
			out = []Episode{aired[part]}
		}
	case s.Type == "anime" && len(release.AbsoluteNumbers) != 0 && release.SpecialAbsoluteNumber == "":
		for _, number := range release.AbsoluteNumbers {
			if !collect(func(e Episode) bool { return e.Absolute == number }) {
				break
			}
		}
	case len(release.Seasons) == 1 && len(release.Episodes) != 0 && !release.FullSeason && !release.SplitEpisode:
		season := release.Seasons[0]
		for _, number := range release.Episodes {
			if !collect(func(e Episode) bool { return e.Season == season && e.Number == number }) {
				break
			}
		}
	}
	return out
}

// reconcileNewTV links or lists TV videos the catalog does not know
// (IMP-079 items 3 and 4). A new video inside a series folder is
// auto-accepted only when its path names episodes of that series that
// have no present file (so it is never an upgrade conflict) and that no
// other new video in this scan names. Otherwise it is unmapped.
func reconcileNewTV(engine releaseparser.Engine, in *Input, out *Result, byPath map[string]*Known, claimed map[string]bool) {
	covered := map[int64]bool{}
	for _, series := range in.Series {
		for _, episode := range series.Episodes {
			if episode.Covered {
				covered[episode.ItemID] = true
			}
		}
	}
	// Episodes whose only present file went missing in this scan are free
	// again; a moved or reappeared file keeps covering its episodes.
	freed := map[int]bool{}
	for _, row := range out.Missing {
		freed[row.ID] = true
	}
	for _, row := range out.Expired {
		freed[row.ID] = true
	}
	stillCovered := map[int64]bool{}
	for _, known := range in.Known {
		if !known.Missing && !freed[known.ID] {
			for _, id := range known.EpisodeIDs {
				stillCovered[id] = true
			}
		}
	}
	for _, row := range out.Reappeared {
		for _, id := range byPath[row.Path].EpisodeIDs {
			stillCovered[id] = true
		}
	}
	for _, known := range in.Known {
		if freed[known.ID] {
			for _, id := range known.EpisodeIDs {
				if !stillCovered[id] {
					delete(covered, id)
				}
			}
		}
	}
	for id := range stillCovered {
		covered[id] = true
	}

	type candidate struct {
		entry    Entry
		series   *Series
		episodes []Episode
	}
	var candidates []candidate
	named := map[int64]int{} // episode → number of new videos naming it
	entries := slices.Clone(in.Listing.Entries)
	slices.SortFunc(entries, func(a, b Entry) int { return strings.Compare(a.Path, b.Path) })
	for _, entry := range entries {
		if entry.Class != ClassVideo || byPath[entry.Path] != nil || claimed[entry.Path] || in.ReservedVideoPaths[entry.Path] {
			continue
		}
		series := seriesFor(in.Series, entry.Path)
		if series == nil {
			out.Unmapped = append(out.Unmapped, Unmapped{Path: entry.Path, Folder: proposalFolder(entry.Path), Reason: UnmappedNewFolder,
				Size: entry.Size, MtimeNs: entry.MtimeNs})
			continue
		}
		relative := path.Join(path.Base(series.Folder), strings.TrimPrefix(entry.Path, series.Folder+"/"))
		episodes := IdentifyEpisodes(engine, series, relative)
		for _, episode := range episodes {
			named[episode.ItemID]++
		}
		candidates = append(candidates, candidate{entry: entry, series: series, episodes: episodes})
	}
	for _, c := range candidates {
		accept := len(c.episodes) != 0
		for _, episode := range c.episodes {
			if covered[episode.ItemID] || named[episode.ItemID] != 1 {
				accept = false
			}
		}
		if !accept {
			out.Unmapped = append(out.Unmapped, Unmapped{Path: c.entry.Path, Folder: c.series.Folder, Reason: UnmappedItemFolder,
				Size: c.entry.Size, MtimeNs: c.entry.MtimeNs})
			continue
		}
		link := Link{ItemID: c.series.TitleSlotID, Path: c.entry.Path, Size: c.entry.Size, MtimeNs: c.entry.MtimeNs, Key: c.entry.Key}
		for _, episode := range c.episodes {
			covered[episode.ItemID] = true
			link.Episodes = append(link.Episodes, TVLinkEpisode{ItemID: episode.ItemID, ItemSlotID: episode.ItemSlotID})
		}
		out.Links = append(out.Links, link)
	}
}
