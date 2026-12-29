package tvimportplan

import (
	"cmp"
	"fmt"
	"io/fs"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/domain/naming"
)

type pathNode struct {
	spelling  string
	directory bool
}

// pathLayout indexes every path prefix so collisions include aliases of
// parent directories and files in the way of a directory.
type pathLayout map[string]pathNode

func safePath(value string) bool {
	if value == "." || !fs.ValidPath(value) || strings.ContainsAny(value, `\:<>"|?*`) ||
		strings.ContainsFunc(value, unicode.IsControl) {
		return false
	}
	for _, part := range strings.Split(value, "/") {
		if strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return false
		}
	}
	return true
}

func (layout pathLayout) add(value string, directory, replace bool) bool {
	if !safePath(value) {
		return false
	}
	for prefix := value; prefix != "."; prefix = path.Dir(prefix) {
		isDir := prefix != value || directory
		key := placement.LibraryPathKey(prefix)
		if node, exists := layout[key]; exists {
			if node.spelling != prefix || node.directory != isDir || !isDir && !replace {
				return false
			}
		} else {
			layout[key] = pathNode{prefix, isDir}
		}
	}
	return true
}

func destinationLayout(current Snapshot) (pathLayout, map[int64][]Incumbent, error) {
	if current.RootID == "" || !safePath(current.SeriesPath) {
		return nil, nil, ErrDestination
	}
	layout := make(pathLayout)
	if !layout.add(current.SeriesPath, true, false) {
		return nil, nil, ErrDestination
	}
	occupied := slices.Clone(current.Occupied)
	slices.SortFunc(occupied, func(a, b Entry) int { return cmp.Compare(a.Path, b.Path) })
	for i, entry := range occupied {
		if i > 0 && occupied[i-1].Path == entry.Path || !layout.add(entry.Path, entry.Mode.IsDir(), false) {
			return nil, nil, fmt.Errorf("%w: occupied path %q", ErrDestination, entry.Path)
		}
	}
	incumbents := slices.Clone(current.Incumbents)
	slices.SortFunc(incumbents, func(a, b Incumbent) int { return cmp.Compare(a.Path, b.Path) })
	byEpisode := make(map[int64][]Incumbent)
	for _, file := range incumbents {
		if len(file.ItemIDs) == 0 || !layout.add(file.Path, false, false) {
			return nil, nil, fmt.Errorf("%w: incumbent %q", ErrDestination, file.Path)
		}
		seen := make(map[int64]bool, len(file.ItemIDs))
		for _, id := range file.ItemIDs {
			if id <= 0 || seen[id] {
				return nil, nil, fmt.Errorf("%w: incumbent links at %q", ErrDestination, file.Path)
			}
			seen[id] = true
			byEpisode[id] = append(byEpisode[id], file)
		}
	}
	return layout, byEpisode, nil
}

func planPlacement(current Snapshot, releaseTitle string, unit unit, layout pathLayout, incumbents map[int64][]Incumbent) (Placement, error) {
	planned := Placement{Source: unit.source}
	tv := naming.TV{
		Series: current.Series,
		File:   naming.EpisodeFile{OriginalReleaseTitle: releaseTitle, OriginalFilename: path.Base(unit.source)},
	}
	ids := make(map[int64]bool, len(unit.episodes))
	for _, episode := range unit.episodes {
		ids[episode.ItemID] = true
		planned.Episodes = append(planned.Episodes, episode.EpisodeRef)
		title := episode.Title
		if title == "" {
			title = "TBA"
		}
		if current.Series.Type == naming.SeriesDaily && episode.AirDate == "" {
			// A daily file is named by its air date; never guess one.
			return Placement{}, fmt.Errorf("%w: episode %d has no air date", ErrDestination, episode.Number)
		}
		tv.Episodes = append(tv.Episodes, naming.Episode{Season: current.Season, Number: episode.Number, Title: title,
			Absolute: episode.Absolute, AirDate: episode.AirDate})
	}

	retire := make(map[string]bool)
	for _, ref := range planned.Episodes {
		for _, file := range incumbents[ref.ItemID] {
			if retire[file.Path] {
				continue
			}
			for _, linked := range file.ItemIDs {
				if !ids[linked] {
					return Placement{}, fmt.Errorf("%w: %q", ErrExistingCoverage, file.Path)
				}
			}
			retire[file.Path] = true
			planned.Retire = append(planned.Retire, file.Path)
		}
	}
	slices.Sort(planned.Retire)

	templates, options := current.Templates.WithBuiltIn(), current.Options
	relative := current.SeriesPath
	if current.SeasonFolder {
		folder, _ := naming.RenderTVSubFolder(templates, tv.Series, current.Season, options)
		if !safePath(folder) || strings.Contains(folder, "/") {
			return Placement{}, ErrDestination
		}
		relative += "/" + folder
	}
	name := path.Base(unit.source)
	if !current.KeepFilename {
		name, _ = naming.RenderTVFile(templates, tv, options, strings.ToLower(path.Ext(unit.source)))
	}
	if !safePath(name) || strings.Contains(name, "/") {
		return Placement{}, ErrDestination
	}
	planned.Destination = relative + "/" + name
	if !layout.add(planned.Destination, false, retire[planned.Destination]) {
		return Placement{}, fmt.Errorf("%w: %q", ErrDestination, planned.Destination)
	}
	return planned, nil
}
