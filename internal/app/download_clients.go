package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"golang.org/x/sys/unix"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gpdl49/bonnyread/internal/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/evaluation/evaluate"
	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

const torrentConfigFile = "torrent-client.json"

type torrentDownloader interface {
	Version(context.Context) (string, error)
	EnsureCategory(context.Context, string) error
	Add(context.Context, qbittorrent.AddRequest) error
	List(context.Context, string, string) ([]qbittorrent.Torrent, error)
	FreeSpace(context.Context) (qbittorrent.Space, error)
	CloseIdleConnections()
}

type torrentSettings struct {
	write sync.Mutex
	value atomic.Pointer[torrentConnection]
}

type torrentConnection struct {
	client torrentDownloader
	url    string
	mode   gen.TorrentClientMode
	target string
}

func newTorrentConnection(config qbittorrent.Config) (*torrentConnection, error) {
	client, err := qbittorrent.New(config)
	if err != nil {
		return nil, err
	}
	// Proxy keys select an instance. Direct credentials may be rotated without
	// changing which instance existing jobs use.
	identity := config.URL
	if config.Mode == qbittorrent.Qui {
		identity += "\x00qui\x00" + config.Secret
	}
	target := sha256.Sum256([]byte(identity))
	return &torrentConnection{client: client, url: config.URL, mode: gen.TorrentClientMode(config.Mode), target: hex.EncodeToString(target[:])}, nil
}

func (app *App) loadTorrentClient() error {
	data, err := os.ReadFile(filepath.Join(app.stateDir, torrentConfigFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("read torrent client settings")
	}
	var config qbittorrent.Config
	if json.Unmarshal(data, &config) != nil {
		return qbittorrent.ErrConfig
	}
	connection, err := newTorrentConnection(config)
	if err != nil {
		return err
	}
	app.torrent.value.Store(connection)
	return nil
}

func (app *App) torrentClient() *torrentConnection { return app.torrent.value.Load() }

func (app *App) swapTorrentClient(connection *torrentConnection) {
	if previous := app.torrent.value.Swap(connection); previous != nil {
		previous.client.CloseIdleConnections()
	}
}

func (app *App) GetTorrentClient(context.Context) (gen.TorrentClient, error) {
	return torrentClientView(app.torrentClient()), nil
}

func torrentClientView(connection *torrentConnection) gen.TorrentClient {
	if connection == nil {
		return gen.TorrentClient{}
	}
	return gen.TorrentClient{Configured: true, Url: &connection.url, Mode: &connection.mode}
}

func (app *App) ReplaceTorrentClient(ctx context.Context, input gen.TorrentClientInput) (gen.TorrentClient, error) {
	config := qbittorrent.Config{URL: strings.TrimRight(strings.TrimSpace(input.Url), "/"), Mode: qbittorrent.AuthMode(input.Mode)}
	if input.Secret != nil {
		config.Secret = *input.Secret
	}
	if input.Username != nil {
		config.User = *input.Username
	}
	connection, err := newTorrentConnection(config)
	if err != nil {
		return gen.TorrentClient{}, problem(http.StatusUnprocessableEntity, "validation_failed", "Enter a base URL and credentials for the selected authentication mode.")
	}
	app.torrent.write.Lock()
	defer app.torrent.write.Unlock()
	if err := ctx.Err(); err != nil {
		return gen.TorrentClient{}, err
	}
	if err := persistTorrentConfig(app.stateDir, config); err != nil {
		connection.client.CloseIdleConnections()
		return gen.TorrentClient{}, err
	}
	app.swapTorrentClient(connection)
	return torrentClientView(connection), nil
}

func persistTorrentConfig(dir string, config qbittorrent.Config) error {
	// This local credential file is outside the database backup archive.
	file, err := os.CreateTemp(dir, ".torrent-client-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if err := errors.Join(json.NewEncoder(file).Encode(config), file.Sync(), file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, torrentConfigFile))
}

func (app *App) DeleteTorrentClient(ctx context.Context) error {
	app.torrent.write.Lock()
	defer app.torrent.write.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := os.Remove(filepath.Join(app.stateDir, torrentConfigFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	app.swapTorrentClient(nil)
	return nil
}

func (app *App) TestTorrentClient(ctx context.Context) (gen.TorrentClientTest, error) {
	connection := app.torrentClient()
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
	connection := app.torrentClient()
	if connection == nil {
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
