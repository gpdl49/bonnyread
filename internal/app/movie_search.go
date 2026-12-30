package app

import (
	"os"

	"github.com/gpdl49/bonnyread/internal/kinds/movie"
)

// R8d composes the runtime bindings for the movie search service.
func (app *App) movieSearch() *movie.Search {
	return movie.NewSearch(app.store, app.releaseParser, app.managed, movie.SearchRuntime{
		Owner:            func() string { return app.server.OwnerName },
		UsenetTarget:     func() string { return app.nzbfastTarget },
		Clock:            app.clock,
		DownloadSpace:    app.downloadSpace,
		WithTorrentSpace: app.withTorrentSpace,
		AvailableBytes:   func(root *os.Root) (*int64, error) { return availableDirectoryBytes(root) },
		JobMetadata:      workflowJobMetadata,
	}, movie.GrabRefusals{
		TorrentNotConfigured: errTorrentNotConfigured, ReleaseBlocked: errReleaseBlocked,
		DownloadExists: errDownloadExists, AdoptedReadOnly: adoptedReadOnly,
	})
}
