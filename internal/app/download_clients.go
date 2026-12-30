package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/identity"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/deluge"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/pathmap"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/rtorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/seeding"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/transmission"
	"github.com/gpdl49/bonnyread/internal/domain/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/platform/health"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const movieTorrentClientID = "movie"

type torrentDownloader interface {
	Version(context.Context) (string, error)
	EnsureCategory(context.Context, string) error
	// Add returns the info hash when the client reports it.
	Add(context.Context, qbittorrent.AddRequest) (string, error)
	List(context.Context, string, string) ([]qbittorrent.Torrent, error)
	FreeSpace(context.Context) (qbittorrent.Space, error)
	Remove(context.Context, string, bool) error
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
	// adapter is the DLD-017 Client over client.
	adapter dlclient.TorrentAdapter
	config  qbittorrent.Config
	target  string
	// paths is the key of the remote path mappings the client applies.
	paths string
	// blackhole is set in blackhole mode, where client only checks health.
	blackhole *store.BlackholeBinding
}

func readTorrentSettings(ctx context.Context, catalog *ent.Client) (*ent.TorrentClient, error) {
	row, err := catalog.TorrentClient.Get(ctx, movieTorrentClientID)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return row, err
}

// hasTorrentCredentials reports a usable client. rTorrent gateways may run
// without authentication; every other mode needs a secret.
// A blackhole needs its saved folders instead.
func hasTorrentCredentials(row *ent.TorrentClient) bool {
	if row != nil && row.Mode == torrentclient.Mode(blackholeMode) {
		return row.Blackhole != nil
	}
	return row != nil && (row.Secret != "" || row.Mode == torrentclient.Mode(rtorrentMode))
}

func torrentConfigured(ctx context.Context, catalog *ent.Client) (bool, error) {
	row, err := readTorrentSettings(ctx, catalog)
	return hasTorrentCredentials(row), err
}

func torrentConfig(row *ent.TorrentClient) qbittorrent.Config {
	if row.Mode == torrentclient.Mode(blackholeMode) && row.Blackhole != nil {
		return blackholeConfig(row.Blackhole)
	}
	return qbittorrent.Config{URL: row.URL, Mode: qbittorrent.AuthMode(row.Mode), User: row.Username, Secret: row.Secret}
}

func torrentTarget(config qbittorrent.Config) string {
	// A Qui proxy key selects the target instance. Direct credentials can
	// rotate without changing which instance owns an existing job.
	identity := config.URL
	if config.Mode == qbittorrent.Qui {
		identity += "\x00qui\x00" + config.Secret
	}
	switch config.Mode {
	case transmissionMode, delugeMode, rtorrentMode:
		identity += "\x00" + string(config.Mode)
	case blackholeMode:
		// The completed folder, owner and pins identify the blackhole.
		identity += "\x00blackhole\x00" + config.User + "\x00" + config.Secret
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
	var paths pathmap.Map
	if config.Mode != blackholeMode {
		// A blackhole runs on this node and needs no mapping.
		if paths, err = loadPathMap(ctx, app.store.Catalog, pathClientTorrent); err != nil {
			return nil, err
		}
	}
	if cached := app.torrent.connection; cached != nil && cached.config == config && cached.paths == paths.Key() {
		return cached, nil
	}
	app.torrent.close()
	var client torrentDownloader
	var binding *store.BlackholeBinding
	if config.Mode == blackholeMode {
		bound := blackholeBinding(row.Blackhole)
		binding = &bound
		client = blackholeDownloader{binding: bound, owner: app.blackholeOwner}
	} else if client, err = newTorrentDownloader(config, app.downloadDir); err != nil {
		return nil, err
	} else {
		client = withPathMap(client, paths)
	}
	adapter := dlclient.TorrentAdapter{Transport: client, Kind: torrentKind(config.Mode), Root: app.downloadDir, Category: qbittorrent.Category}
	connection := &torrentConnection{client: client, adapter: adapter, config: config, target: torrentTarget(config), paths: paths.Key(), blackhole: binding}
	app.torrent.connection = connection
	return connection, nil
}

// torrentKind names the transport of an authentication mode.
func torrentKind(mode qbittorrent.AuthMode) dlclient.TorrentKind {
	switch mode {
	case blackholeMode:
		return dlclient.Blackhole
	case transmissionMode:
		return dlclient.Transmission
	case delugeMode:
		return dlclient.Deluge
	case rtorrentMode:
		return dlclient.RTorrent
	}
	return dlclient.QBittorrent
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
	seeding := seedingSettings(row)
	return gen.TorrentClient{Configured: hasTorrentCredentials(row), Url: &row.URL, Mode: &mode, Seeding: &seeding,
		Blackhole: blackholeResponse(row.Blackhole)}, nil
}

func seedingSettings(row *ent.TorrentClient) gen.TorrentSeedingSettings {
	return gen.TorrentSeedingSettings{
		Removal: gen.TorrentSeedingSettingsRemoval(row.Removal), RemoveLinkedData: row.RemoveLinkedData,
		SeedMode: gen.SeedObligationMode(row.SeedMode), SeedRatio: row.SeedRatio, SeedSeconds: row.SeedSeconds,
		StallPublicSeconds: row.StallPublicSeconds, StallPrivateSeconds: row.StallPrivateSeconds, SeedPollSeconds: row.SeedPollSeconds,
	}
}

// defaultSeedingSettings are the schema defaults for a new client.
func defaultSeedingSettings() gen.TorrentSeedingSettings {
	return gen.TorrentSeedingSettings{Removal: gen.TorrentSeedingSettingsRemovalRemove, SeedMode: gen.RatioOrTime,
		SeedRatio: 1, SeedSeconds: 259200, StallPublicSeconds: 21600, StallPrivateSeconds: 86400, SeedPollSeconds: 300}
}

func validSeedingSettings(s gen.TorrentSeedingSettings) bool {
	return s.Removal.Valid() && seeding.ValidMode(string(s.SeedMode)) &&
		s.SeedRatio >= 0 && s.SeedRatio <= 100 && s.SeedSeconds >= 0 && s.SeedSeconds <= 31536000 &&
		s.StallPublicSeconds >= 60 && s.StallPublicSeconds <= 2592000 &&
		s.StallPrivateSeconds >= 60 && s.StallPrivateSeconds <= 2592000 &&
		s.SeedPollSeconds >= 1 && s.SeedPollSeconds <= 86400
}

func (app *App) ReplaceTorrentClient(ctx context.Context, input gen.TorrentClientInput) (gen.TorrentClient, error) {
	if !input.Mode.Valid() {
		// The public API decides which transports can be saved.
		return gen.TorrentClient{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Choose a supported connection.")
	}
	var config qbittorrent.Config
	var hole *model.BlackholeClient
	if qbittorrent.AuthMode(input.Mode) == blackholeMode {
		if input.Url != nil || input.Username != nil || input.Secret != nil || input.Blackhole == nil {
			return gen.TorrentClient{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Enter the watch and completed folders, without a URL or credentials.")
		}
		var err error
		if hole, err = app.validateBlackhole(*input.Blackhole); err != nil {
			return gen.TorrentClient{}, err
		}
		config = blackholeConfig(hole)
	} else {
		if input.Url == nil || input.Blackhole != nil {
			return gen.TorrentClient{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Enter a base URL and credentials for the selected authentication mode.")
		}
		config = qbittorrent.Config{URL: strings.TrimRight(strings.TrimSpace(*input.Url), "/"), Mode: qbittorrent.AuthMode(input.Mode)}
		if input.Secret != nil {
			config.Secret = *input.Secret
		}
		if input.Username != nil {
			config.User = *input.Username
		}
		client, err := newTorrentDownloader(config, app.downloadDir)
		if err != nil {
			return gen.TorrentClient{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Enter a base URL and credentials for the selected authentication mode.")
		}
		client.CloseIdleConnections()
	}
	if input.Seeding != nil && !validSeedingSettings(*input.Seeding) {
		return gen.TorrentClient{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Enter seeding settings within the allowed ranges.")
	}
	// The blackhole folders are not stored as credentials.
	storedUser, storedSecret := config.User, config.Secret
	if hole != nil {
		storedUser, storedSecret = "", ""
	}

	var saved gen.TorrentSeedingSettings
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		saved = defaultSeedingSettings()
		if current, err := readTorrentSettings(ctx, tx.Catalog); err != nil {
			return err
		} else if current != nil {
			saved = seedingSettings(current)
		}
		if input.Seeding != nil {
			saved = *input.Seeding
		}
		// Both supported databases accept numbered parameters. Upsert the
		// singleton atomically when two replicas receive an initial save.
		_, err := tx.SQL.ExecContext(ctx, `INSERT INTO torrent_clients (id, url, mode, username, secret,
				removal, remove_linked_data, seed_mode, seed_ratio, seed_seconds, stall_public_seconds, stall_private_seconds, seed_poll_seconds)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)
			ON CONFLICT (id) DO UPDATE SET url = excluded.url, mode = excluded.mode,
				username = excluded.username, secret = excluded.secret, removal = excluded.removal,
				remove_linked_data = excluded.remove_linked_data, seed_mode = excluded.seed_mode,
				seed_ratio = excluded.seed_ratio, seed_seconds = excluded.seed_seconds,
				stall_public_seconds = excluded.stall_public_seconds, stall_private_seconds = excluded.stall_private_seconds,
				seed_poll_seconds = excluded.seed_poll_seconds`, movieTorrentClientID,
			config.URL, string(config.Mode), storedUser, storedSecret,
			string(saved.Removal), saved.RemoveLinkedData, string(saved.SeedMode), saved.SeedRatio, saved.SeedSeconds,
			saved.StallPublicSeconds, saved.StallPrivateSeconds, saved.SeedPollSeconds)
		if err != nil {
			return err
		}
		if input.Seeding != nil {
			if err := syncStallPolicies(ctx, tx, saved.StallPublicSeconds, saved.StallPrivateSeconds); err != nil {
				return err
			}
		}
		if err := syncBlackholeAgePolicy(ctx, tx, hole); err != nil {
			return err
		}
		update := tx.Catalog.TorrentClient.UpdateOneID(movieTorrentClientID)
		if hole != nil {
			update.SetBlackhole(hole)
		} else {
			update.ClearBlackhole()
		}
		if err := update.Exec(ctx); err != nil {
			return err
		}
		if err := app.syncDownloadClientPoll(ctx, tx); err != nil {
			return err
		}
		return outboundSettingsChange(audit, "torrent_client", "updated", movieTorrentClientID)
	})
	if err != nil {
		return gen.TorrentClient{}, err
	}
	app.closeTorrentClient()
	mode := gen.TorrentClientMode(config.Mode)
	return gen.TorrentClient{Configured: true, Url: &config.URL, Mode: &mode, Seeding: &saved, Blackhole: blackholeResponse(hole)}, nil
}

func (app *App) DeleteTorrentClient(ctx context.Context) error {
	err := app.auditTransact(ctx, func(tx *store.Tx, audit *identity.AuditSink) error {
		count, err := tx.Catalog.TorrentClient.Delete().Where(torrentclient.IDEQ(movieTorrentClientID)).Exec(ctx)
		if err != nil || count == 0 {
			return err
		}
		if err := app.schedules().Delete(ctx, tx, downloadClientPollKey(movieTorrentClientID)); err != nil {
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
	version, err := connection.adapter.Version(ctx)
	switch {
	case errors.Is(err, transmission.ErrVersion):
		return gen.TorrentClientTest{}, problem(http.StatusUnprocessableEntity, "provider_unavailable", "This Transmission version is not supported. Use Transmission 4.0.x (RPC v17).")
	case errors.Is(err, rtorrent.ErrVersion):
		return gen.TorrentClientTest{}, problem(http.StatusUnprocessableEntity, "provider_unavailable", "This rTorrent version is not supported. Use rTorrent "+rtorrent.Version+".")
	case errors.Is(err, errBlackholeOwner):
		return gen.TorrentClientTest{}, problem(http.StatusUnprocessableEntity, "provider_unavailable", "This node does not own the blackhole. Test it on the node that saved it.")
	case connection.blackhole != nil && err != nil:
		return gen.TorrentClientTest{}, problem(http.StatusUnprocessableEntity, "provider_unavailable", "The blackhole folders are missing or were replaced. Save the client again.")
	case errors.Is(err, deluge.ErrDisconnected):
		return gen.TorrentClientTest{}, problem(http.StatusUnprocessableEntity, "provider_unavailable", "The Deluge Web UI is not connected to a daemon. Connect it in the Web UI's connection manager.")
	}
	if err != nil {
		return gen.TorrentClientTest{}, problem(http.StatusUnprocessableEntity, "provider_unavailable", "Could not connect to the torrent client. Check the URL and credentials.")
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
	space, err := connection.adapter.FreeSpace(probe)
	if err == nil && health.SameFilesystem(space.SavePath, app.downloadDir) {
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
