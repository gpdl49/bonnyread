package app

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/httpx"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
)

// A fresh install starts without an indexer, a download client or a library
// (11-api-and-clients.md F1, F2): the core serves setup and first run, and
// health reports what is still missing. Work that needs a missing piece
// fails with a clear error instead of stopping the process.

// errDownloaderNotConfigured is returned by every call of the stand-in
// download client.
var errDownloaderNotConfigured = errors.New("no download client is configured (BONNYREAD_NZBFAST_URL and BONNYREAD_NZBFAST_KEY_FILE)")

type unconfiguredDownloader struct{}

func (unconfiguredDownloader) Verify(context.Context, string) error {
	return errDownloaderNotConfigured
}
func (unconfiguredDownloader) Add(context.Context, string, []byte) (nzbfast.AddReceipt, error) {
	return nzbfast.AddReceipt{}, errDownloaderNotConfigured
}
func (unconfiguredDownloader) Observe(context.Context, string, string) (nzbfast.Observation, error) {
	return nzbfast.Observation{}, errDownloaderNotConfigured
}

// optionalPair accepts both values or neither; one without the other is a
// configuration mistake worth stopping for.
func optionalPair(name, origin, key string) (bool, error) {
	switch {
	case origin == "" && key == "":
		return false, nil
	case origin == "" || key == "":
		return false, fmt.Errorf("the %s needs both its URL and its key file, or neither", name)
	}
	return true, nil
}

func (app *App) setupUpstreams(config Config) error {
	indexer, err := optionalPair("indexer", config.IndexerOrigin, config.IndexerKey)
	if err != nil {
		return err
	}
	if indexer {
		if err = app.managed.ConfigureLegacyIndexer(config.IndexerOrigin, config.IndexerKey); err != nil {
			return err
		}
	}
	app.keepCompleted, app.keepFailed = config.NZBFastKeepCompleted, config.NZBFastKeepFailed
	downloader, err := optionalPair("download client", config.NZBFastOrigin, config.NZBFastKey)
	if err != nil {
		return err
	}
	if !downloader {
		app.downloader = unconfiguredDownloader{}
		return nil
	}
	nzb, err := nzbfast.NewWithEgress(config.NZBFastOrigin, config.NZBFastKey, func(ctx context.Context) (*httpx.Proxy, string, error) {
		return settings.Proxy(ctx, app.store.Catalog, settings.DownloadClients(), nil)
	})
	if err != nil {
		return err
	}
	nzb.EnableOrphanReceipts(filepath.Join(config.StateDir, "nzbfast-orphan-receipts"))
	// Remote path mappings apply to every NZBFast call (DLD-024).
	app.downloader = torrenttransport.MappedNZBFast{Client: nzb, Catalog: app.store.Catalog}
	return nil
}

// defaultDownloadDir is used when BONNYREAD_DOWNLOAD_DIR is unset, so the
// placement and health code always have a directory: <state>/downloads.
func defaultDownloadDir(config Config) (string, error) {
	if config.DownloadDir != "" {
		return config.DownloadDir, nil
	}
	dir := filepath.Join(config.StateDir, "downloads")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("create the default download directory: %w", err)
	}
	return dir, nil
}

// upstreamsCheck raises a warning for each piece a fresh install still lacks.
type upstreamsCheck struct{ app *App }

func (upstreamsCheck) ID() string              { return "upstreams" }
func (upstreamsCheck) Scope() health.Scope     { return health.ScopeCluster }
func (upstreamsCheck) Interval() time.Duration { return 10 * time.Minute }
func (upstreamsCheck) Triggers() []string      { return nil }

func (check upstreamsCheck) Run(ctx context.Context) ([]health.Issue, error) {
	var issues []health.Issue
	managed, err := check.app.store.Catalog.Indexer.Query().Exist(ctx)
	if err != nil {
		return nil, err
	}
	if check.app.managed.LegacyIndexer() == nil && !managed {
		issues = append(issues, health.Issue{Code: "indexer_not_configured", Severity: health.SeverityWarning, Subject: "indexer"})
	}
	if _, ok := check.app.downloader.(unconfiguredDownloader); ok {
		issues = append(issues, health.Issue{Code: "download_client_not_configured", Severity: health.SeverityWarning, Subject: "nzbfast"})
	}
	roots, err := check.app.store.Catalog.RootFolder.Query().Count(ctx)
	if err != nil {
		return nil, err
	}
	if roots == 0 {
		issues = append(issues, health.Issue{Code: "library_not_configured", Severity: health.SeverityWarning, Subject: "library"})
	}
	return issues, nil
}
