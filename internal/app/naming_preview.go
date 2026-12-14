package app

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/naming"
	release "github.com/gpdl49/bonnyread/internal/releaseparser/movie"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/store/ent/mediafile"
	"github.com/gpdl49/bonnyread/internal/store/ent/movie"
)

type namingSample = struct {
	Path     string                         `json:"path"`
	Source   gen.NamingPreviewSamplesSource `json:"source"`
	Title    string                         `json:"title"`
	Warnings []string                       `json:"warnings"`
	Year     int                            `json:"year"`
}

func (app *App) PreviewNaming(ctx context.Context, input gen.NamingPreviewRequest) (gen.NamingPreview, error) {
	result := gen.NamingPreview{Issues: namingIssues(input.Templates, input.Options), Samples: []namingSample{}}
	scheme := gen.NamingScheme{Templates: input.Templates, Options: input.Options}
	add := func(movie naming.Movie, originalName string, source gen.NamingPreviewSamplesSource) {
		path, warnings := renderMovieScheme(scheme, movie, originalName)
		codes := make([]string, 0, len(warnings))
		for _, warning := range warnings {
			codes = append(codes, string(warning.Code))
		}
		result.Samples = append(result.Samples, namingSample{Title: movie.Title, Year: movie.Year, Source: source, Path: path, Warnings: codes})
	}
	add(naming.Movie{
		Title: "Lantern Harbor", Year: 2024, QualityTitle: "Bluray-1080p",
		ReleaseGroup: "Example", OriginalReleaseTitle: "Lantern.Harbor.2024.1080p-Example",
		EditionTags: "Director's Cut", IMDbID: "tt1234567", TMDbID: 12345,
		MediaInfo: &naming.MediaInfo{VideoCodec: "x264", VideoBitDepth: 8, AudioCodec: "DTS", AudioChannels: "5.1"},
	}, "Lantern.Harbor.2024.1080p-Example.mkv", gen.Sample)
	add(naming.Movie{Title: "Café & Cinema: Part 2?", Year: 2011}, "Cafe.And.Cinema.2011.mp4", gen.Sample)

	catalog, err := app.store.Catalog.Movie.Query().Order(ent.Asc(movie.FieldID)).Limit(20).All(ctx)
	if err != nil || len(catalog) == 0 {
		return result, err
	}
	ids := make([]int, 0, len(catalog))
	for _, row := range catalog {
		ids = append(ids, row.ID)
	}
	downloads, err := importedNamingDownloads(app.store.Catalog).Where(download.MovieIDIn(ids...)).All(ctx)
	if err != nil {
		return gen.NamingPreview{}, err
	}
	latest := make(map[int]*ent.Download, len(catalog))
	for _, row := range downloads {
		if latest[row.MovieID] == nil {
			latest[row.MovieID] = row
		}
	}
	files, err := app.store.Catalog.MediaFile.Query().Where(mediafile.MovieIDIn(ids...)).
		Order(ent.Asc(mediafile.FieldID)).All(ctx)
	if err != nil {
		return gen.NamingPreview{}, err
	}
	firstFile := make(map[int]string, len(catalog))
	for _, file := range files {
		if firstFile[file.MovieID] == "" {
			firstFile[file.MovieID] = filepath.Base(file.Path)
		}
	}
	for _, row := range catalog {
		name, title := firstFile[row.ID], ""
		if download := latest[row.ID]; download != nil {
			name, title = namingDownloadInputs(download)
		}
		add(namingMovie(row, title), name, gen.Catalog)
	}
	return result, nil
}

func namingMovie(row *ent.Movie, releaseTitle string) naming.Movie {
	movie := naming.Movie{Title: row.Title, Year: row.Year, OriginalReleaseTitle: releaseTitle}
	setID := func(id string) {
		switch {
		case strings.HasPrefix(id, "imdb:"):
			movie.IMDbID = strings.TrimPrefix(id, "imdb:")
		case strings.HasPrefix(id, "tmdb:"):
			movie.TMDbID, _ = strconv.Atoi(strings.TrimPrefix(id, "tmdb:"))
		}
	}
	for _, id := range row.ExternalIds {
		setID(id)
	}
	setID(row.MetadataID)
	if releaseTitle != "" {
		parsed, err := release.Parse(releaseTitle)
		if err == nil {
			movie.EditionTags = strings.Join(parsed.Editions, " ")
			movie.ReleaseGroup = parsed.Attributes.Group
			movie.QualityProper = parsed.Attributes.Revision.Version > 1 || parsed.Attributes.Revision.IsRepack
			movie.QualityReal = parsed.Attributes.Revision.Real > 0
			source := map[string]string{
				"bluray": "Bluray", "webdl": "WEBDL", "webrip": "WEBRip", "hdtv": "HDTV", "dvd": "DVD",
			}[parsed.Attributes.Source]
			if source != "" && parsed.Attributes.Resolution > 0 {
				movie.QualityTitle = source + "-" + strconv.Itoa(parsed.Attributes.Resolution) + "p"
			}
		}
	}
	return movie
}

func renderMovieScheme(scheme gen.NamingScheme, movie naming.Movie, originalName string) (string, []naming.Warning) {
	if scheme.Builtin {
		return naming.RenderBuiltInMovie(movie, strings.ToLower(filepath.Ext(originalName)))
	}
	return naming.RenderMoviePath(scheme.Templates.ContainerFolder, scheme.Templates.File, rendererOptions(scheme.Options),
		scheme.Options.Rename, movie, originalName)
}
