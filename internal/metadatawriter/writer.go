// Package metadatawriter writes the text sidecars media servers read beside
// library files: Kodi NFO files and Plex .plexmatch files (06-import.md
// IMP-074, IMP-075).
//
// The writers emit only ids, titles, original titles, years, numbers and
// dates. They never emit descriptions, taglines, ratings, certifications,
// genres or images, because metadata source terms limit them
// (08-metadata.md MET-066, MET-067).
package metadatawriter

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"path"
	"slices"
	"strings"
)

// MediaKind is the media kind a writer serves.
type MediaKind string

const (
	KindMovie MediaKind = "movie"
	KindTV    MediaKind = "tv"
)

// ItemType says what an Item describes.
type ItemType string

const (
	ItemMovie   ItemType = "movie"
	ItemSeries  ItemType = "series"
	ItemEpisode ItemType = "episode"
)

// IDs are the external ids of an item. An empty value is unknown.
type IDs struct{ TMDB, TVDB, IMDB string }

// Item is a movie, series or episode. It deliberately has no field for a
// description, rating, genre or image.
type Item struct {
	Type          ItemType
	Title         string
	OriginalTitle string
	// Year is 0 when unknown.
	Year int
	// Date is the release or air date as YYYY-MM-DD, or empty.
	Date string
	// Season and Episode number an episode; Show is its series title.
	Season, Episode int
	Show            string
	// Folder is the root-relative folder that belongs to this movie or series
	// alone, or empty when there is none. Only it receives folder sidecars.
	Folder string
	IDs    IDs
}

// MediaFile is a library file by its root-relative, slash-separated path.
type MediaFile struct{ Path string }

// ExtraSpec is a sidecar to write. RelPath is root-relative.
type ExtraSpec struct {
	RelPath string
	Content func() (io.Reader, error)
	// Hash is the SHA-256 of the content.
	Hash []byte
}

// MetadataWriter produces the sidecars of one media server family (IMP-074).
type MetadataWriter interface {
	ID() string
	Kinds() []MediaKind
	ForItem(ctx context.Context, item Item, files []MediaFile) []ExtraSpec
	ForFile(ctx context.Context, file MediaFile, items []Item) []ExtraSpec
}

// All returns every writer, ordered by id.
func All() []MetadataWriter { return []MetadataWriter{Kodi{}, Plex{}} }

// IDsOfWriters returns the ids of All.
func IDsOfWriters() []string {
	var ids []string
	for _, writer := range All() {
		ids = append(ids, writer.ID())
	}
	return ids
}

// Serves reports whether writer handles kind.
func Serves(writer MetadataWriter, kind MediaKind) bool { return slices.Contains(writer.Kinds(), kind) }

func spec(rel string, content []byte) ExtraSpec {
	sum := sha256.Sum256(content)
	return ExtraSpec{RelPath: rel, Hash: sum[:],
		Content: func() (io.Reader, error) { return bytes.NewReader(content), nil }}
}

func inFolder(folder, name string) (string, bool) {
	if folder == "" || folder == "." {
		return "", false
	}
	return path.Join(folder, name), true
}

func besideStem(file, ext string) string { return strings.TrimSuffix(file, path.Ext(file)) + ext }
