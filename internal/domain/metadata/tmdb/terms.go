package tmdb

import (
	"bytes"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

// HardMaxAge is TMDb's cache limit: documents, copied fields and cached
// images must be refreshed or purged within 180 days (MET-064, MET-065).
const HardMaxAge = hardMaxAge

// purgedKeys are the descriptive fields a terms purge removes: descriptions,
// TMDb ratings and certification text (MET-066). Ids, titles, original titles,
// years and release dates are kept (MET-067, OPN-132 default).
var purgedKeys = []string{"overview", "tagline", "vote_average", "vote_count", "popularity", "certification",
	"content_ratings"}

// isImageKey reports whether a key names a TMDb image path or list.
func isImageKey(key string) bool {
	return key == "images" || key == "file_path" || strings.HasSuffix(key, "_path")
}

// PurgeDocument removes the TMDb descriptions, ratings, certification text and
// image references from a cached TMDb document (MET-066), at any depth, and
// returns the image paths it referenced so the media-cover cache can evict
// them. The result is deterministic.
func PurgeDocument(doc json.RawMessage) (json.RawMessage, []string, error) {
	decoder := json.NewDecoder(bytes.NewReader(doc))
	decoder.UseNumber()
	var value any
	if err := decoder.Decode(&value); err != nil {
		return nil, nil, errors.New("TMDb document is not valid JSON")
	}
	var images []string
	kept := purge(value, &images)
	slices.Sort(images)
	images = slices.Compact(images)
	out, err := json.Marshal(kept)
	if err != nil {
		return nil, nil, err
	}
	return out, images, nil
}

func purge(value any, images *[]string) any {
	switch typed := value.(type) {
	case map[string]any:
		for key, child := range typed {
			switch {
			case isImageKey(key):
				collectImages(child, images)
				delete(typed, key)
			case slices.Contains(purgedKeys, key):
				delete(typed, key)
			default:
				typed[key] = purge(child, images)
			}
		}
		return typed
	case []any:
		for i, child := range typed {
			typed[i] = purge(child, images)
		}
		return typed
	}
	return value
}

func collectImages(value any, images *[]string) {
	switch typed := value.(type) {
	case string:
		if strings.HasPrefix(typed, "/") {
			*images = append(*images, typed)
		}
	case map[string]any:
		for key, child := range typed {
			if isImageKey(key) || key == "posters" || key == "backdrops" || key == "logos" || key == "stills" ||
				key == "profiles" {
				collectImages(child, images)
			}
		}
	case []any:
		for _, child := range typed {
			collectImages(child, images)
		}
	}
}
