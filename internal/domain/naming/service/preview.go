package app

import (
	"context"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
)

type namingSample = struct {
	Path     string                         `json:"path"`
	Source   gen.NamingPreviewSamplesSource `json:"source"`
	Title    string                         `json:"title"`
	Warnings []string                       `json:"warnings"`
	Year     int                            `json:"year"`
}

func warningCodes(warnings []naming.Warning) []string {
	codes := make([]string, 0, len(warnings))
	for _, warning := range warnings {
		codes = append(codes, string(warning.Code))
	}
	return codes
}

func (app *App) PreviewNaming(ctx context.Context, input gen.NamingPreviewRequest) (gen.NamingPreview, error) {
	kind, err := namingKind(string(valueOf(input.Kind)))
	if err != nil {
		return gen.NamingPreview{}, err
	}
	result := gen.NamingPreview{Issues: namingIssues(kind, input.Templates, input.Options), Samples: []namingSample{}}
	scheme := gen.NamingScheme{Templates: input.Templates, Options: input.Options}
	if kind == namingscheme.KindTv {
		previewTVSamples(&result, scheme)
		return result, nil
	}
	add := func(movie naming.Movie, originalName string, source gen.NamingPreviewSamplesSource) {
		path, warnings := renderMovieScheme(scheme, movie, originalName)
		result.Samples = append(result.Samples, namingSample{Title: movie.Title, Year: movie.Year, Source: source, Path: path, Warnings: warningCodes(warnings)})
	}
	add(naming.Movie{
		Title: "Lantern Harbor", Year: 2024, QualityTitle: "Bluray-1080p",
		ReleaseGroup: "Example", OriginalReleaseTitle: "Lantern.Harbor.2024.1080p-Example",
		EditionTags: "Director's Cut", IMDbID: "tt1234567", TMDbID: 12345,
		MediaInfo: &naming.MediaInfo{VideoCodec: "x264", VideoBitDepth: 8, AudioCodec: "DTS", AudioChannels: "5.1"},
	}, "Lantern.Harbor.2024.1080p-Example.mkv", gen.Sample)
	add(naming.Movie{Title: "Café & Cinema: Part 2?", Year: 2011}, "Cafe.And.Cinema.2011.mp4", gen.Sample)

	catalog, err := store.AllMovies(ctx, app.store.Catalog)
	if err != nil || len(catalog) == 0 {
		return result, err
	}
	catalog = catalog[:min(len(catalog), 20)]
	ids := make([]int64, 0, len(catalog))
	for _, row := range catalog {
		ids = append(ids, row.ID)
	}
	downloads, err := importedNamingDownloads(app.store.Catalog).Where(download.HasTargetsWith(downloadtarget.ItemIDIn(ids...))).
		WithTargets().All(ctx)
	if err != nil {
		return gen.NamingPreview{}, err
	}
	latest := make(map[int64]*ent.Download, len(catalog))
	for _, row := range downloads {
		for _, target := range row.Edges.Targets {
			if latest[target.ItemID] == nil {
				latest[target.ItemID] = row
			}
		}
	}
	firstFile := make(map[int64]string, len(catalog))
	for _, row := range catalog {
		files, err := store.MovieFilesOf(ctx, app.store.Catalog, row.ID)
		if err != nil {
			return gen.NamingPreview{}, err
		}
		var first int64
		for _, file := range files {
			if first == 0 || file.ID < first {
				first, firstFile[row.ID] = file.ID, filepath.Base(file.Path)
			}
		}
	}
	for _, row := range catalog {
		name, title := firstFile[row.ID], ""
		if download := latest[row.ID]; download != nil {
			name, title = namingDownloadInputs(download)
		}
		add(namingMovie(app.releaseParser, row, title), name, gen.Catalog)
	}
	return result, nil
}

func namingMovie(engine releaseparser.Engine, row *store.Movie, releaseTitle string) naming.Movie {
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
		parsed, err := engine.ParseMovie(releaseTitle)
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

// previewTVSamples renders built-in standard, daily, anime and multi-episode
// samples with season folders on.
func previewTVSamples(result *gen.NamingPreview, scheme gen.NamingScheme) {
	absolute := func(n int) *int { return &n }
	samples := []struct {
		tv   naming.TV
		name string
	}{
		{naming.TV{
			Series:   naming.Series{Type: naming.SeriesStandard, Title: "Lantern Harbor", Year: 2024, TVDBID: 81189},
			Episodes: []naming.Episode{{Season: 1, Number: 2, Title: "The Pier", AirDate: "2024-03-08"}},
			File: naming.EpisodeFile{QualityTitle: "WEBDL-1080p", ReleaseGroup: "Example",
				OriginalReleaseTitle: "Lantern.Harbor.S01E02.1080p.WEB-DL-Example"},
		}, "Lantern.Harbor.S01E02.1080p.WEB-DL-Example.mkv"},
		{naming.TV{
			Series:   naming.Series{Type: naming.SeriesStandard, Title: "Lantern Harbor", Year: 2024},
			Episodes: []naming.Episode{{Season: 1, Number: 3, Title: "Low Tide (1)"}, {Season: 1, Number: 4, Title: "Low Tide (2)"}},
		}, "Lantern.Harbor.S01E03E04.mkv"},
		{naming.TV{
			Series:   naming.Series{Type: naming.SeriesDaily, Title: "Evening Ledger", Year: 2019},
			Episodes: []naming.Episode{{Season: 2025, Number: 51, Title: "Guest: A. Reader", AirDate: "2025-03-14"}},
		}, "Evening.Ledger.2025.03.14.mkv"},
		{naming.TV{
			Series:   naming.Series{Type: naming.SeriesAnime, Title: "Star Courier", Year: 2021},
			Episodes: []naming.Episode{{Season: 2, Number: 1, Absolute: absolute(13), Title: "Departure"}},
		}, "[Group] Star Courier - 13 [1080p].mkv"},
		{naming.TV{
			Series:   naming.Series{Type: naming.SeriesStandard, Title: "Lantern Harbor", Year: 2024},
			Episodes: []naming.Episode{{Season: 0, Number: 1, Title: "Behind the Lighthouse"}},
		}, "Lantern.Harbor.S00E01.mkv"},
	}
	for _, sample := range samples {
		folder, warnings := naming.Render(tvSchemeTemplates(scheme).ContainerFolder,
			naming.Context{Slot: naming.SlotContainerFolder, TV: &sample.tv, Options: rendererOptions(scheme.Options)})
		rest, more := renderTVScheme(scheme, sample.tv, true, sample.name)
		path := ""
		if folder != "" && rest != "" {
			path = folder + "/" + rest
		}
		result.Samples = append(result.Samples, namingSample{Title: sample.tv.Series.Title, Year: sample.tv.Series.Year,
			Source: gen.Sample, Path: path, Warnings: warningCodes(append(warnings, more...))})
	}
}

// renderTVScheme renders a TV file's path below its series folder: the
// season sub-folder when seasonFolder is set, then the episode file chosen by
// series type (IMP-097). With rename off the original file name is kept. It
// returns "" when a component renders empty.
func renderTVScheme(scheme gen.NamingScheme, tv naming.TV, seasonFolder bool, originalName string) (string, []naming.Warning) {
	templates, options := tvSchemeTemplates(scheme), rendererOptions(scheme.Options)
	var parts []string
	var warnings []naming.Warning
	if seasonFolder && len(tv.Episodes) != 0 {
		season := tv.Episodes[0].Season
		for _, episode := range tv.Episodes[1:] {
			season = min(season, episode.Season)
		}
		folder, issues := naming.RenderTVSubFolder(templates, tv.Series, season, options)
		parts, warnings = append(parts, folder), append(warnings, issues...)
	}
	file := path.Base(strings.ReplaceAll(originalName, "\\", "/"))
	if scheme.Options.Rename {
		var issues []naming.Warning
		file, issues = naming.RenderTVFile(templates, tv, options, strings.ToLower(path.Ext(file)))
		warnings = append(warnings, issues...)
	}
	parts = append(parts, file)
	for _, part := range parts {
		if part == "" || part == "." || part == "/" {
			return "", warnings
		}
	}
	return strings.Join(parts, "/"), warnings
}

func renderMovieScheme(scheme gen.NamingScheme, movie naming.Movie, originalName string) (string, []naming.Warning) {
	if scheme.Builtin {
		return naming.RenderBuiltInMovie(movie, strings.ToLower(filepath.Ext(originalName)))
	}
	return naming.RenderMoviePath(scheme.Templates.ContainerFolder, scheme.Templates.File, rendererOptions(scheme.Options),
		scheme.Options.Rename, movie, originalName)
}
