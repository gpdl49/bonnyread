package metadatawriter

import (
	"context"
	"fmt"
	"strings"
)

// Plex writes .plexmatch hint files.
type Plex struct{}

func (Plex) ID() string         { return "plex" }
func (Plex) Kinds() []MediaKind { return []MediaKind{KindMovie, KindTV} }

// ForItem writes .plexmatch in a movie or series folder.
func (Plex) ForItem(_ context.Context, item Item, _ []MediaFile) []ExtraSpec {
	rel, ok := inFolder(item.Folder, ".plexmatch")
	if !ok || item.Type != ItemMovie && item.Type != ItemSeries {
		return nil
	}
	var content strings.Builder
	line := func(key, value string) {
		// One hint per line: a line break in a value must not start another.
		if value = strings.Join(strings.Fields(value), " "); value != "" {
			fmt.Fprintf(&content, "%s: %s\n", key, value)
		}
	}
	line("title", item.Title)
	if item.Year > 0 {
		line("year", fmt.Sprint(item.Year))
	}
	line("tmdbid", item.IDs.TMDB)
	line("tvdbid", item.IDs.TVDB)
	line("imdbid", item.IDs.IMDB)
	return []ExtraSpec{spec(rel, []byte(content.String()))}
}

// ForFile writes nothing: .plexmatch is a folder hint.
func (Plex) ForFile(context.Context, MediaFile, []Item) []ExtraSpec { return nil }
