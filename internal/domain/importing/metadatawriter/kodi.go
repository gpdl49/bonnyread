package metadatawriter

import (
	"context"
	"encoding/xml"
)

// Kodi writes NFO files, which Jellyfin and Emby read too.
type Kodi struct{}

func (Kodi) ID() string         { return "kodi" }
func (Kodi) Kinds() []MediaKind { return []MediaKind{KindMovie, KindTV} }

// ForItem writes tvshow.nfo in a series folder. A movie's NFO is per file.
func (Kodi) ForItem(_ context.Context, item Item, _ []MediaFile) []ExtraSpec {
	rel, ok := inFolder(item.Folder, "tvshow.nfo")
	if item.Type != ItemSeries || !ok {
		return nil
	}
	return []ExtraSpec{spec(rel, nfo(nfoElement("tvshow", item)))}
}

// ForFile writes <stem>.nfo. A multi-episode file gets one episodedetails
// element per episode.
func (Kodi) ForFile(_ context.Context, file MediaFile, items []Item) []ExtraSpec {
	var elements []nfoDocument
	for _, item := range items {
		switch item.Type {
		case ItemMovie:
			elements = append(elements, nfoElement("movie", item))
		case ItemEpisode:
			elements = append(elements, nfoElement("episodedetails", item))
		}
	}
	if len(elements) == 0 {
		return nil
	}
	return []ExtraSpec{spec(besideStem(file.Path, ".nfo"), nfo(elements...))}
}

// nfoDocument lists every element a Kodi NFO may carry here. Adding a
// description, rating, genre or artwork element would break the source terms.
type nfoDocument struct {
	XMLName       xml.Name
	Title         string     `xml:"title"`
	OriginalTitle string     `xml:"originaltitle,omitempty"`
	ShowTitle     string     `xml:"showtitle,omitempty"`
	Season        *int       `xml:"season,omitempty"`
	Episode       *int       `xml:"episode,omitempty"`
	Year          int        `xml:"year,omitempty"`
	Premiered     string     `xml:"premiered,omitempty"`
	Aired         string     `xml:"aired,omitempty"`
	UniqueIDs     []uniqueID `xml:"uniqueid"`
}

type uniqueID struct {
	Type    string `xml:"type,attr"`
	Default bool   `xml:"default,attr,omitempty"`
	Value   string `xml:",chardata"`
}

func nfoElement(name string, item Item) nfoDocument {
	doc := nfoDocument{XMLName: xml.Name{Local: name}, Title: item.Title, OriginalTitle: item.OriginalTitle, Year: item.Year}
	ids := []uniqueID{{Type: "tmdb", Value: item.IDs.TMDB}, {Type: "tvdb", Value: item.IDs.TVDB}, {Type: "imdb", Value: item.IDs.IMDB}}
	switch item.Type {
	case ItemEpisode:
		doc.ShowTitle, doc.Aired = item.Show, item.Date
		doc.Season, doc.Episode = &item.Season, &item.Episode
		ids[0], ids[1] = ids[1], ids[0]
	case ItemSeries:
		doc.Premiered = item.Date
		ids[0], ids[1] = ids[1], ids[0]
	default:
		doc.Premiered = item.Date
	}
	// The first known id is the default: TMDb for a movie, TVDB for TV.
	for _, id := range ids {
		if id.Value == "" {
			continue
		}
		id.Default = len(doc.UniqueIDs) == 0
		doc.UniqueIDs = append(doc.UniqueIDs, id)
	}
	return doc
}

func nfo(elements ...nfoDocument) []byte {
	content := []byte(`<?xml version="1.0" encoding="UTF-8" standalone="yes"?>` + "\n")
	for _, element := range elements {
		// Marshalling a struct of strings, ints and bools cannot fail.
		raw, err := xml.MarshalIndent(element, "", "  ")
		if err != nil {
			panic(err)
		}
		content = append(append(content, raw...), '\n')
	}
	return content
}
