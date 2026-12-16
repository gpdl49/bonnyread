package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/gpdl49/bonnyread/internal/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
	"github.com/gpdl49/bonnyread/internal/store"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/ent/torrentclient"
)

const movieTorrentClientID = "movie"

type torrentDownloader interface {
	Version(context.Context) (string, error)
	EnsureCategory(context.Context, string) error
	Add(context.Context, qbittorrent.AddRequest) error
	List(context.Context, string, string) ([]qbittorrent.Torrent, error)
	FreeSpace(context.Context) (qbittorrent.Space, error)
	CloseIdleConnections()
}

// torrentSettings caches the HTTP transport and its session. The catalog is
// read before each use so a settings change on another replica takes effect.
type torrentSettings struct {
	mu         sync.Mutex
	connection *torrentConnection
}

type torrentConnection struct {
	client torrentDownloader
	config qbittorrent.Config
	target string
}

func readTorrentSettings(ctx context.Context, catalog *ent.Client) (*ent.TorrentClient, error) {
	row, err := catalog.TorrentClient.Get(ctx, movieTorrentClientID)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return row, err
}

func hasTorrentCredentials(row *ent.TorrentClient) bool {
	return row != nil && row.Secret != ""
}

func torrentConfigured(ctx context.Context, catalog *ent.Client) (bool, error) {
	row, err := readTorrentSettings(ctx, catalog)
	return hasTorrentCredentials(row), err
}

func torrentConfig(row *ent.TorrentClient) qbittorrent.Config {
	return qbittorrent.Config{URL: row.URL, Mode: qbittorrent.AuthMode(row.Mode), User: row.Username, Secret: row.Secret}
}

func torrentTarget(config qbittorrent.Config) string {
	// A Qui proxy key selects the target instance. Direct credentials can
	// rotate without changing which instance owns an existing job.
	identity := config.URL
	if config.Mode == qbittorrent.Qui {
		identity += "\x00qui\x00" + config.Secret
	}
	target := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(target[:])
}

func (app *App) torrentClient(ctx context.Context) (*torrentConnection, error) {
	app.torrent.mu.Lock()
	defer app.torrent.mu.Unlock()
	row, err := readTorrentSettings(ctx, app.store.Catalog)
	if err != nil {
		return nil, err
	}
	if !hasTorrentCredentials(row) {
		app.torrent.close()
		return nil, nil
	}
	config := torrentConfig(row)
	if cached := app.torrent.connection; cached != nil && cached.config == config {
		return cached, nil
	}
	app.torrent.close()
	client, err := qbittorrent.New(config)
	if err != nil {
		return nil, err
	}
	connection := &torrentConnection{client: client, config: config, target: torrentTarget(config)}
	app.torrent.connection = connection
	return connection, nil
}

func (settings *torrentSettings) close() {
	if settings.connection != nil {
		settings.connection.client.CloseIdleConnections()
		settings.connection = nil
	}
}

func (app *App) closeTorrentClient() {
	app.torrent.mu.Lock()
	defer app.torrent.mu.Unlock()
	app.torrent.close()
}

func (app *App) GetTorrentClient(ctx context.Context) (gen.TorrentClient, error) {
	row, err := readTorrentSettings(ctx, app.store.Catalog)
	if err != nil || row == nil {
		return gen.TorrentClient{}, err
	}
	mode := gen.TorrentClientMode(row.Mode)
	return gen.TorrentClient{Configured: hasTorrentCredentials(row), Url: &row.URL, Mode: &mode}, nil
}

func (app *App) ReplaceTorrentClient(ctx context.Context, input gen.TorrentClientInput) (gen.TorrentClient, error) {
	config := qbittorrent.Config{URL: strings.TrimRight(strings.TrimSpace(input.Url), "/"), Mode: qbittorrent.AuthMode(input.Mode)}
	if input.Secret != nil {
		config.Secret = *input.Secret
	}
	if input.Username != nil {
		config.User = *input.Username
	}
	client, err := qbittorrent.New(config)
	if err != nil {
		return gen.TorrentClient{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Enter a base URL and credentials for the selected authentication mode.")
	}
	client.CloseIdleConnections()

	err = app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		// Both supported databases accept numbered parameters. Upsert the
		// singleton atomically when two replicas receive an initial save.
		_, err := tx.SQL.ExecContext(ctx, `INSERT INTO torrent_clients (id, url, mode, username, secret)
			VALUES ($1, $2, $3, $4, $5)
			ON CONFLICT (id) DO UPDATE SET url = excluded.url, mode = excluded.mode,
				username = excluded.username, secret = excluded.secret`, movieTorrentClientID,
			config.URL, string(config.Mode), config.User, config.Secret)
		if err != nil {
			return err
		}
		return outboundSettingsChange(audit, "torrent_client", "updated", movieTorrentClientID)
	})
	if err != nil {
		return gen.TorrentClient{}, err
	}
	app.closeTorrentClient()
	mode := gen.TorrentClientMode(config.Mode)
	return gen.TorrentClient{Configured: true, Url: &config.URL, Mode: &mode}, nil
}

func (app *App) DeleteTorrentClient(ctx context.Context) error {
	err := app.transact(ctx, func(tx *store.Tx, audit *auditLog) error {
		count, err := tx.Catalog.TorrentClient.Delete().Where(torrentclient.IDEQ(movieTorrentClientID)).Exec(ctx)
		if err != nil || count == 0 {
			return err
		}
		return outboundSettingsChange(audit, "torrent_client", "deleted", movieTorrentClientID)
	})
	if err == nil {
		app.closeTorrentClient()
	}
	return err
}

func (app *App) TestTorrentClient(ctx context.Context) (gen.TorrentClientTest, error) {
	connection, err := app.torrentClient(ctx)
	if err != nil {
		return gen.TorrentClientTest{}, err
	}
	if connection == nil {
		return gen.TorrentClientTest{}, problem(http.StatusConflict, "protocol_unsupported", "Configure a torrent client first.")
	}
	version, err := connection.client.Version(ctx)
	if err != nil {
		return gen.TorrentClientTest{}, problem(http.StatusUnprocessableEntity, "provider_unavailable", "Could not connect to WebAPI v2. Check the URL and credentials.")
	}
	return gen.TorrentClientTest{WebApiVersion: version}, nil
}

type torrentSpaceKey struct{}

func (app *App) withTorrentSpace(ctx context.Context) context.Context {
	connection, err := app.torrentClient(ctx)
	if err != nil || connection == nil {
		return ctx
	}
	probe, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	sample := evaluate.Space{Location: "downloadClient"}
	space, err := connection.client.FreeSpace(probe)
	if err == nil && sameFilesystem(space.DefaultSavePath, app.downloadDir) {
		sample.Available = space.Available
	}
	if sample.Available == nil {
		if root, err := os.OpenRoot(app.downloadDir); err == nil {
			sample.Available, _ = availableDirectoryBytes(root)
			root.Close()
		}
	}
	return context.WithValue(ctx, torrentSpaceKey{}, sample)
}

func torrentEvaluationTarget(ctx context.Context, target evaluate.Target, protocol string) evaluate.Target {
	if protocol != "torrent" || len(target.FreeSpace) == 0 {
		return target
	}
	sample, ok := ctx.Value(torrentSpaceKey{}).(evaluate.Space)
	if !ok {
		sample = evaluate.Space{Location: "downloadClient"}
	}
	target.FreeSpace = append([]evaluate.Space{sample}, target.FreeSpace[1:]...)
	return target
}

func sameFilesystem(left, right string) bool {
	if !filepath.IsAbs(left) || !filepath.IsAbs(right) {
		return false
	}
	var a, b unix.Stat_t
	return unix.Stat(left, &a) == nil && unix.Stat(right, &b) == nil && a.Dev == b.Dev
}
