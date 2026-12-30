package movie

import (
	"context"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"

	namingsvc "github.com/gpdl49/bonnyread/internal/domain/naming/service"

	"github.com/gpdl49/bonnyread/internal/domain/naming"
	"github.com/gpdl49/bonnyread/internal/domain/releaseparser"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
)

type Naming struct {
	parser func() releaseparser.Engine
}

func NewNaming(parser func() releaseparser.Engine) *Naming {
	return &Naming{parser: parser}
}

func (*Naming) Movies(ctx context.Context, catalog *ent.Client) ([]*catalogrow.Movie, error) {
	return catalogrow.AllMovies(ctx, catalog)
}

func (*Naming) PublishFiles(ctx context.Context, tx *store.Tx, id int64) error {
	return PublishFiles(ctx, tx, id)
}

// MoviePreviewInputs reads the facts needed for movie naming previews.
func (n *Naming) MoviePreviewInputs(ctx context.Context, client *ent.Client, catalog []*catalogrow.Movie) ([]namingsvc.MoviePreviewInput, error) {
	engine := n.parser()
	ids := make([]int64, 0, len(catalog))
	for _, row := range catalog {
		ids = append(ids, row.ID)
	}
	downloads, err := namingsvc.ImportedNamingDownloads(client).Where(download.HasTargetsWith(downloadtarget.ItemIDIn(ids...))).
		WithTargets().All(ctx)
	if err != nil {
		return nil, err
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
		files, err := catalogrow.MovieFilesOf(ctx, client, row.ID)
		if err != nil {
			return nil, err
		}
		var first int64
		for _, file := range files {
			if first == 0 || file.ID < first {
				first, firstFile[row.ID] = file.ID, filepath.Base(file.Path)
			}
		}
	}
	inputs := make([]namingsvc.MoviePreviewInput, 0, len(catalog))
	for _, row := range catalog {
		name, title := firstFile[row.ID], ""
		if download := latest[row.ID]; download != nil {
			name, title = namingsvc.NamingDownloadInputs(download)
		}
		inputs = append(inputs, namingsvc.MoviePreviewInput{Movie: NamingMovie(engine, row, title), OriginalName: name})
	}
	return inputs, nil
}

func NamingMovie(engine releaseparser.Engine, row *catalogrow.Movie, releaseTitle string) naming.Movie {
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
