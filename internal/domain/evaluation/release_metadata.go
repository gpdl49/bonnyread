package evaluation

import (
	"context"
	"strconv"
	"strings"
	"unicode"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func languageValues(input string) []string {
	return strings.FieldsFunc(input, func(r rune) bool {
		return unicode.IsSpace(r) || r == ',' || r == ';' || r == '|'
	})
}

// RestoreRelease recovers the allowlisted facts saved with a search result.
// Older results still supply the facts they originally stored.
func RestoreRelease(ctx context.Context, client *ent.Client, selected model.Release, indexerID string) (acquisition.Release, error) {
	release := acquisition.Release{Title: selected.Title, Protocol: selected.Protocol, Size: selected.SizeBytes, Download: selected.NZBURL}
	if metadata := selected.Metadata; metadata != nil {
		release.Attributes, release.PublishedAt = metadata.Attributes, metadata.PublishedAt
	}
	row, err := client.Indexer.Get(ctx, indexerID)
	if err != nil && !ent.IsNotFound(err) {
		return release, err
	}
	return managed.WithEvaluationIndexer(release, row), nil
}

func ReleaseMetadata(release acquisition.Release, verdicts ...evaluate.Decision) *model.ReleaseMetadata {
	meta := &model.ReleaseMetadata{PublishedAt: release.PublishedAt, Attributes: map[string]string{},
		IndexerTags: release.IndexerTags, IndexerDefinition: release.IndexerDefinition}
	if len(verdicts) > 0 {
		meta.Languages, meta.OriginalLanguage = verdicts[0].Languages, verdicts[0].OriginalLanguage
	}
	for _, name := range []string{
		"languages", "language", "uploader", "category", "announcetype", "origin", "releaseorigin", "trackertags",
		"seeders", "leechers", "peers", "downloadvolumefactor", "uploadvolumefactor", "infohash", "tvdbid", "imdb", "imdbid", "tmdb", "tmdbid",
	} {
		if value := release.Attributes[name]; value != "" {
			meta.Attributes[name] = value
		}
	}
	if meta.Attributes["category"] == "" && len(release.Categories) == 1 {
		meta.Attributes["category"] = strconv.Itoa(release.Categories[0])
	}
	if meta.PublishedAt.IsZero() && len(meta.Attributes) == 0 && len(meta.Languages) == 0 {
		return nil
	}
	return meta
}
