// Package tvimportplan matches a finished TV pack payload listing to one
// authorized release and plans its library placements in one TitleSlot. Files
// are matched by canonical season and episode claims; the series type and the
// resolved naming scheme decide the destination names (IMP-097, DOM-044).
package tvimportplan

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
)

var (
	ErrAuthorization    = errors.New("invalid or stale TV import authorization")
	ErrUnsafePayload    = errors.New("unsafe TV payload entry")
	ErrGrabMismatch     = errors.New("video does not identify episodes in the release")
	ErrFolderMismatch   = errors.New("video and folder coverage disagree")
	ErrDuplicateEpisode = errors.New("more than one video claims an episode")
	ErrMissingEpisode   = errors.New("payload is missing a covered episode")
	ErrMixedGain        = errors.New("one video mixes authorized and unauthorized episodes")
	ErrExistingCoverage = errors.New("placement would retire a file with additional episode links")
	ErrDestination      = errors.New("invalid or occupied TV import destination")
)

// EpisodeRef binds the stable catalog Item ID to its canonical number in
// the authorized season. A renumbering must invalidate the old authorization.
type EpisodeRef struct {
	ItemID int64
	Number int
}

type Episode struct {
	EpisodeRef
	Title string
	// Absolute is the canonical absolute number, used by anime templates.
	Absolute *int
	// AirDate is the network-local YYYY-MM-DD air date, required for a
	// daily series (IMP-097, IMP-098).
	AirDate string
}

// Authorization is the captured release decision for one TitleSlot. Covered
// is the entire advertised set. Gain contains only the authorized Item IDs.
type Authorization struct {
	ReleaseTitle  string
	TitleSlotID   int64
	SeasonID      int64
	Season        int
	Covered       []EpisodeRef
	Gain          []int64
	SkipMixedGain bool
}

// Snapshot is the current catalog and destination view for the same
// TitleSlot and its verified writable root. Episodes is the complete list
// for SeasonID in canonical numbering.
type Snapshot struct {
	Series       naming.Series
	Aliases      []string // Approved aliases for this season.
	SeasonID     int64
	Season       int
	Episodes     []Episode
	TitleSlotID  int64
	RootID       string
	SeriesPath   string // Slash-separated path relative to RootID.
	SeasonFolder bool   // Effective setting after resolving defaults.

	// Templates and Options are the resolved naming scheme (DOM-044). Empty
	// file templates select naming.BuiltInTVTemplates. Series.Type chooses
	// the standard, daily or anime file template (IMP-097). KeepFilename is
	// a scheme with rename off: the payload's file name is kept.
	Templates    naming.TVTemplates
	Options      naming.Options
	KeepFilename bool

	// Incumbents are files in this slot linked to episodes in the season.
	// Each entry must carry all its links, including any outside the season.
	Incumbents []Incumbent
	// Occupied is the rest of the destination listing relative to RootID.
	// Directories can be explicit or implied by their descendants.
	Occupied []Entry
}

type Incumbent struct {
	Path    string
	ItemIDs []int64
}

// Entry is a slash-separated relative path and its lstat mode. Sample is
// optional evidence supplied by discovery/probe for a regular sample video.
type Entry struct {
	Path   string
	Mode   fs.FileMode
	Sample bool
}

type Placement struct {
	Source      string
	Destination string
	Episodes    []EpisodeRef
	Retire      []string // Incumbent paths relative to Plan.RootID.
}

type Plan struct {
	RootID      string
	TitleSlotID int64
	Placements  []Placement
	MixedGain   []EpisodeRef
}

// Build returns an all-or-nothing plan using the supplied authorization,
// catalog and file listings. Every covered episode must occur
// exactly once, including pack episodes outside the gain. Files entirely
// outside the gain are skipped. Placements are ordered by their lowest
// canonical episode number and retirement paths are sorted bytewise.
func Build(engine releaseparser.Engine, auth Authorization, current Snapshot, payload []Entry) (Plan, error) {
	titles := append([]string{current.Series.Title}, current.Aliases...)
	coverage, gain, err := authorizedCoverage(engine, auth, current, titles)
	if err != nil {
		return Plan{}, err
	}
	units, err := matchPayload(engine, payload, titles, auth.Season, current.Series.Year, coverage, gain, true, auth.SkipMixedGain)
	if err != nil {
		return Plan{}, err
	}
	layout, incumbents, err := destinationLayout(current)
	if err != nil {
		return Plan{}, err
	}
	plan := Plan{RootID: current.RootID, TitleSlotID: current.TitleSlotID}
	for _, unit := range units {
		if unit.mixed {
			for _, ep := range unit.episodes {
				if gain[ep.ItemID] {
					plan.MixedGain = append(plan.MixedGain, ep.EpisodeRef)
				}
			}
			continue
		}
		placement, err := planPlacement(current, auth.ReleaseTitle, unit, layout, incumbents)
		if err != nil {
			return Plan{}, err
		}
		plan.Placements = append(plan.Placements, placement)
	}
	return plan, nil
}

// JournalSources verifies the source names and episode identities of an
// existing plan without recalculating its saved library destinations.
func JournalSources(engine releaseparser.Engine, auth Authorization, current Snapshot, payload []Entry) (map[string][]EpisodeRef, error) {
	titles := append([]string{current.Series.Title}, current.Aliases...)
	coverage, gain, err := authorizedCoverage(engine, auth, current, titles)
	if err != nil {
		return nil, err
	}
	units, err := matchPayload(engine, payload, titles, auth.Season, current.Series.Year, coverage, gain, false, auth.SkipMixedGain)
	if err != nil {
		return nil, err
	}
	result := make(map[string][]EpisodeRef, len(units))
	var count int
	for _, unit := range units {
		if unit.mixed {
			continue
		}
		for _, episode := range unit.episodes {
			result[unit.source] = append(result[unit.source], episode.EpisodeRef)
			count++
		}
	}
	if !auth.SkipMixedGain && count != len(gain) {
		return nil, ErrGrabMismatch
	}
	return result, nil
}

// knownSeriesType accepts the three series types. Payload matching reads
// canonical season and episode claims for all of them; the type only picks
// the file template (IMP-097).
func knownSeriesType(kind naming.SeriesType) bool {
	return kind == naming.SeriesStandard || kind == naming.SeriesDaily || kind == naming.SeriesAnime
}

func authorizedCoverage(engine releaseparser.Engine, auth Authorization, current Snapshot, titles []string) (map[int]Episode, map[int64]bool, error) {
	if auth.TitleSlotID <= 0 || auth.TitleSlotID != current.TitleSlotID ||
		auth.SeasonID <= 0 || auth.SeasonID != current.SeasonID ||
		auth.Season <= 0 || auth.Season != current.Season || !knownSeriesType(current.Series.Type) ||
		strings.TrimSpace(current.Series.Title) == "" {
		return nil, nil, ErrAuthorization
	}
	release, ok := namedCoverage(engine, auth.ReleaseTitle, titles, current.Series.Year)
	if !ok || release.Season != auth.Season {
		return nil, nil, fmt.Errorf("%w: release coverage", ErrAuthorization)
	}

	catalog := make(map[int]Episode, len(current.Episodes))
	ids := make(map[int64]bool, len(current.Episodes))
	for _, episode := range current.Episodes {
		if episode.Number <= 0 || episode.ItemID <= 0 || ids[episode.ItemID] || catalog[episode.Number].ItemID != 0 {
			return nil, nil, fmt.Errorf("%w: ambiguous season snapshot", ErrAuthorization)
		}
		catalog[episode.Number] = episode
		ids[episode.ItemID] = true
	}
	total := len(release.Episodes)
	if release.FullSeason {
		total = len(catalog)
	}
	if total == 0 || total != len(auth.Covered) || len(auth.Gain) == 0 ||
		!auth.SkipMixedGain && !release.FullSeason && len(auth.Gain) != total {
		return nil, nil, fmt.Errorf("%w: incomplete coverage or gain", ErrAuthorization)
	}
	coverage := make(map[int]Episode, total)
	clear(ids)
	for _, ref := range auth.Covered {
		episode, found := catalog[ref.Number]
		_, inRelease := slices.BinarySearch(release.Episodes, ref.Number)
		if !found || episode.EpisodeRef != ref || ids[ref.ItemID] || !release.FullSeason && !inRelease {
			return nil, nil, fmt.Errorf("%w: covered episode identity", ErrAuthorization)
		}
		coverage[ref.Number] = episode
		ids[ref.ItemID] = true
	}
	gain := make(map[int64]bool, len(auth.Gain))
	for _, id := range auth.Gain {
		if !ids[id] || gain[id] {
			return nil, nil, fmt.Errorf("%w: gain episode identity", ErrAuthorization)
		}
		gain[id] = true
	}
	return coverage, gain, nil
}

func namedCoverage(engine releaseparser.Engine, name string, titles []string, year int) (releaseparser.Coverage, bool) {
	for _, title := range titles {
		if coverage, start, ok := engine.MatchTVCoverage(name, title, year); ok && !ambiguousSuffix.MatchString(name[start:]) {
			return coverage, true
		}
	}
	return releaseparser.Coverage{}, false
}

type unit struct {
	source   string
	episodes []Episode
	mixed    bool
}

func matchPayload(engine releaseparser.Engine, payload []Entry, titles []string, season, year int, coverage map[int]Episode, gain map[int64]bool, requireFullCoverage, skipMixed bool) ([]unit, error) {
	entries := slices.Clone(payload)
	slices.SortFunc(entries, func(a, b Entry) int { return cmp.Compare(a.Path, b.Path) })
	layout := make(pathLayout)
	for i, entry := range entries {
		if i > 0 && entries[i-1].Path == entry.Path ||
			(!entry.Mode.IsRegular() && !entry.Mode.IsDir()) ||
			!layout.add(entry.Path, entry.Mode.IsDir(), false) {
			return nil, fmt.Errorf("%w: %q", ErrUnsafePayload, entry.Path)
		}
	}
	var units []unit
	seen := make(map[int]bool, len(coverage))
	for _, entry := range entries {
		if entry.Mode.IsDir() || entry.Sample {
			continue
		}
		switch strings.ToLower(path.Ext(entry.Path)) {
		case ".srt", ".ass", ".ssa", ".vtt", ".sub", ".idx", ".sup", ".nfo", ".txt", ".jpg", ".jpeg", ".png", ".webp":
			continue // Sidecars are outside the video plan.
		case ".mp4", ".mkv":
		default:
			return nil, fmt.Errorf("%w: unsupported file %q", ErrUnsafePayload, entry.Path)
		}
		if auxiliaryVideo(entry.Path) {
			continue
		}
		name := path.Base(entry.Path)
		numbers, ok := videoEpisodes(engine, strings.TrimSuffix(name, path.Ext(name)), titles, season, year)
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrGrabMismatch, entry.Path)
		}
		if !foldersAgree(engine, path.Dir(entry.Path), titles, season, year, numbers, coverage) {
			return nil, fmt.Errorf("%w: %q", ErrFolderMismatch, entry.Path)
		}
		placement := unit{source: entry.Path}
		gained := 0
		for _, number := range numbers {
			episode, found := coverage[number]
			if !found {
				return nil, fmt.Errorf("%w: %q episode %d", ErrGrabMismatch, entry.Path, number)
			}
			if seen[number] {
				return nil, fmt.Errorf("%w: %q episode %d", ErrDuplicateEpisode, entry.Path, number)
			}
			seen[number] = true
			placement.episodes = append(placement.episodes, episode)
			if gain[episode.ItemID] {
				gained++
			}
		}
		if gained == 0 {
			continue
		}
		if gained != len(numbers) {
			if !skipMixed {
				return nil, fmt.Errorf("%w: %q", ErrMixedGain, entry.Path)
			}
			placement.mixed = true
		}
		units = append(units, placement)
	}
	if requireFullCoverage && len(seen) != len(coverage) {
		missing := make([]int, 0, len(coverage)-len(seen))
		for number := range coverage {
			if !seen[number] {
				missing = append(missing, number)
			}
		}
		slices.Sort(missing)
		return nil, fmt.Errorf("%w: %v", ErrMissingEpisode, missing)
	}
	slices.SortFunc(units, func(a, b unit) int { return cmp.Compare(a.episodes[0].Number, b.episodes[0].Number) })
	return units, nil
}
