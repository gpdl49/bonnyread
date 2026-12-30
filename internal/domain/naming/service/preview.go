package service

import (
	"context"
	"path"
	"path/filepath"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/namingscheme"
)

type PreviewSample struct {
	Path     string
	Source   NamingPreviewSamplesSource
	Title    string
	Warnings []string
	Year     int
}

func warningCodes(warnings []naming.Warning) []string {
	codes := make([]string, 0, len(warnings))
	for _, warning := range warnings {
		codes = append(codes, string(warning.Code))
	}
	return codes
}

func (svc *Service) PreviewNaming(ctx context.Context, input NamingPreviewRequest) (NamingPreview, error) {
	kind, err := namingKind(string(value(input.Kind)))
	if err != nil {
		return NamingPreview{}, err
	}
	result := NamingPreview{Issues: NamingIssues(kind, input.Templates, input.Options), Samples: []PreviewSample{}}
	scheme := NamingScheme{Templates: input.Templates, Options: input.Options}
	if kind == namingscheme.KindTv {
		previewTVSamples(&result, scheme)
		return result, nil
	}
	add := func(movie naming.Movie, originalName string, source NamingPreviewSamplesSource) {
		path, warnings := RenderMovieScheme(scheme, movie, originalName)
		result.Samples = append(result.Samples, PreviewSample{Title: movie.Title, Year: movie.Year, Source: source, Path: path, Warnings: warningCodes(warnings)})
	}
	add(naming.Movie{
		Title: "Lantern Harbor", Year: 2024, QualityTitle: "Bluray-1080p",
		ReleaseGroup: "Example", OriginalReleaseTitle: "Lantern.Harbor.2024.1080p-Example",
		EditionTags: "Director's Cut", IMDbID: "tt1234567", TMDbID: 12345,
		MediaInfo: &naming.MediaInfo{VideoCodec: "x264", VideoBitDepth: 8, AudioCodec: "DTS", AudioChannels: "5.1"},
	}, "Lantern.Harbor.2024.1080p-Example.mkv", Sample)
	add(naming.Movie{Title: "Café & Cinema: Part 2?", Year: 2011}, "Cafe.And.Cinema.2011.mp4", Sample)

	catalog, err := svc.moviePreviews.Movies(ctx, svc.store.Catalog)
	if err != nil || len(catalog) == 0 {
		return result, err
	}
	catalog = catalog[:min(len(catalog), 20)]
	inputs, err := svc.moviePreviews.Inputs(ctx, svc.store.Catalog, catalog)
	if err != nil {
		return NamingPreview{}, err
	}
	for _, input := range inputs {
		add(input.Movie, input.OriginalName, Catalog)
	}
	return result, nil
}

func previewTVSamples(result *NamingPreview, scheme NamingScheme) {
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
		folder, warnings := naming.Render(TVSchemeTemplates(scheme).ContainerFolder,
			naming.Context{Slot: naming.SlotContainerFolder, TV: &sample.tv, Options: RendererOptions(scheme.Options)})
		rest, more := RenderTVScheme(scheme, sample.tv, true, sample.name)
		path := ""
		if folder != "" && rest != "" {
			path = folder + "/" + rest
		}
		result.Samples = append(result.Samples, PreviewSample{Title: sample.tv.Series.Title, Year: sample.tv.Series.Year,
			Source: Sample, Path: path, Warnings: warningCodes(append(warnings, more...))})
	}
}

// renderTVScheme renders a TV file's path below its series folder: the
// season sub-folder when seasonFolder is set, then the episode file chosen by
// series type (IMP-097). With rename off the original file name is kept. It
// returns "" when a component renders empty.
func RenderTVScheme(scheme NamingScheme, tv naming.TV, seasonFolder bool, originalName string) (string, []naming.Warning) {
	templates, options := TVSchemeTemplates(scheme), RendererOptions(scheme.Options)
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

func RenderMovieScheme(scheme NamingScheme, movie naming.Movie, originalName string) (string, []naming.Warning) {
	if scheme.Builtin {
		return naming.RenderBuiltInMovie(movie, strings.ToLower(filepath.Ext(originalName)))
	}
	return naming.RenderMoviePath(scheme.Templates.ContainerFolder, scheme.Templates.File, RendererOptions(scheme.Options),
		scheme.Options.Rename, movie, originalName)
}
