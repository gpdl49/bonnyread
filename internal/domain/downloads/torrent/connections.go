package torrent

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/blackhole"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadpathmapping"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/repo"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/pathmap"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/torrentclient"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

const MovieClientID = "movie"

// Clients caches the HTTP transport and its session. The catalog is
// read before each use so a settings change on another replica takes effect.
type Clients struct {
	transports *Transports
	mu         sync.Mutex
	connection *Connection
}

// Transports supplies the startup registrations to the runtime.
// Partly constructed App fixtures use the same built-in factories.
func (settings *Clients) Transports() *Transports {
	if settings.transports == nil {
		return NewTransports()
	}
	return settings.transports
}

type Connection struct {
	Client Downloader
	// adapter is the DLD-017 Client over client.
	Adapter dlclient.TorrentAdapter
	config  qbittorrent.Config
	Target  string
	// paths is the key of the remote path mappings the client applies.
	paths string
	// blackhole is set in blackhole mode, where client only checks health.
	Blackhole *repo.BlackholeBinding
}

func (c *Connection) URL() string { return c.config.URL }

func (c *Connection) Mode() qbittorrent.AuthMode { return c.config.Mode }

func ReadSettings(ctx context.Context, catalog *ent.Client) (*ent.TorrentClient, error) {
	row, err := catalog.TorrentClient.Get(ctx, MovieClientID)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	return row, err
}

// HasCredentials reports a usable client. rTorrent gateways may run
// without authentication; every other mode needs a secret.
// A blackhole needs its saved folders instead.
func HasCredentials(row *ent.TorrentClient) bool {
	if row != nil && row.Mode == torrentclient.Mode(BlackholeMode) {
		return row.Blackhole != nil
	}
	return row != nil && (row.Secret != "" || row.Mode == torrentclient.Mode(RTorrentMode))
}

func Configured(ctx context.Context, catalog *ent.Client) (bool, error) {
	row, err := ReadSettings(ctx, catalog)
	return HasCredentials(row), err
}

func Config(row *ent.TorrentClient) qbittorrent.Config {
	if row.Mode == torrentclient.Mode(BlackholeMode) && row.Blackhole != nil {
		return BlackholeConfig(row.Blackhole)
	}
	return qbittorrent.Config{URL: row.URL, Mode: qbittorrent.AuthMode(row.Mode), User: row.Username, Secret: row.Secret}
}

func Target(config qbittorrent.Config) string {
	// A Qui proxy key selects the target instance. Direct credentials can
	// rotate without changing which instance owns an existing job.
	identity := config.URL
	if config.Mode == qbittorrent.Qui {
		identity += "\x00qui\x00" + config.Secret
	}
	switch config.Mode {
	case TransmissionMode, DelugeMode, RTorrentMode:
		identity += "\x00" + string(config.Mode)
	case BlackholeMode:
		// The completed folder, owner and pins identify the blackhole.
		identity += "\x00blackhole\x00" + config.User + "\x00" + config.Secret
	}
	target := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(target[:])
}

// NZBFastTarget identifies the configured API endpoint. The API key gives
// access to the endpoint and may rotate without changing its identity.
func NZBFastTarget(origin string) string {
	if origin == "" {
		return ""
	}
	return Target(qbittorrent.Config{URL: strings.TrimRight(origin, "/")})
}

// CurrentTarget reads torrent routing from the catalog without making any
// client calls. It can be used in the transaction that authorizes an effect.
func CurrentTarget(ctx context.Context, catalog *ent.Client) (string, error) {
	row, err := ReadSettings(ctx, catalog)
	if err != nil || !HasCredentials(row) {
		return "", err
	}
	return Target(Config(row)), nil
}

func (settings *Clients) Connection(ctx context.Context, catalog *ent.Client, root string, owner model.BlackholeOwner) (*Connection, error) {
	settings.mu.Lock()
	defer settings.mu.Unlock()
	row, err := ReadSettings(ctx, catalog)
	if err != nil {
		return nil, err
	}
	if !HasCredentials(row) {
		settings.close()
		return nil, nil
	}
	config := Config(row)
	var paths pathmap.Map
	if config.Mode != BlackholeMode {
		// A blackhole runs on this node and needs no mapping.
		if paths, err = LoadPathMap(ctx, catalog, PathClientTorrent); err != nil {
			return nil, err
		}
	}
	if cached := settings.connection; cached != nil && cached.config == config && cached.paths == paths.Key() {
		return cached, nil
	}
	settings.close()
	var client Downloader
	var binding *repo.BlackholeBinding
	if config.Mode == BlackholeMode {
		bound := blackholeBinding(row.Blackhole)
		binding = &bound
		client = blackholeDownloader{binding: bound, owner: owner}
	} else if client, err = settings.Transports().Open(config, root); err != nil {
		return nil, err
	} else {
		client = WithPathMap(client, paths)
	}
	adapter := dlclient.TorrentAdapter{Transport: client, Kind: Kind(config.Mode), Root: root, Category: qbittorrent.Category}
	connection := &Connection{Client: client, Adapter: adapter, config: config, Target: Target(config), paths: paths.Key(), Blackhole: binding}
	settings.connection = connection
	return connection, nil
}

// Kind names the transport of an authentication mode.
func Kind(mode qbittorrent.AuthMode) dlclient.TorrentKind {
	switch mode {
	case BlackholeMode:
		return dlclient.Blackhole
	case TransmissionMode:
		return dlclient.Transmission
	case DelugeMode:
		return dlclient.Deluge
	case RTorrentMode:
		return dlclient.RTorrent
	}
	return dlclient.QBittorrent
}

func (settings *Clients) close() {
	if settings.connection != nil {
		settings.connection.Client.CloseIdleConnections()
		settings.connection = nil
	}
}

func (settings *Clients) Close() {
	settings.mu.Lock()
	defer settings.mu.Unlock()
	settings.close()
}

// Register installs startup's transport factories before a connection is opened.
func (settings *Clients) Register() {
	settings.transports = NewTransports()
}

var ErrBlackholeOwner = errors.New("this node does not own the torrent blackhole")

// blackholeConfig is the comparable connection key and target identity of a
// saved blackhole. The settle time is excluded, so editing it does not
// orphan downloads in flight.
func BlackholeConfig(hole *model.BlackholeClient) qbittorrent.Config {
	return qbittorrent.Config{URL: hole.WatchDir, Mode: BlackholeMode, User: hole.CompletedDir,
		Secret: fmt.Sprintf("%s/%s/%d:%d/%d:%d", hole.Node, hole.Namespace,
			hole.WatchPin.Device, hole.WatchPin.Inode, hole.CompletedPin.Device, hole.CompletedPin.Inode)}
}

func blackholeBinding(hole *model.BlackholeClient) repo.BlackholeBinding {
	return repo.BlackholeBinding{
		Node: hole.Node, Namespace: hole.Namespace, Watch: hole.WatchDir, Completed: hole.CompletedDir,
		WatchPin:     blackhole.FileID{Device: hole.WatchPin.Device, Inode: hole.WatchPin.Inode},
		CompletedPin: blackhole.FileID{Device: hole.CompletedPin.Device, Inode: hole.CompletedPin.Inode},
	}
}

const (
	PathClientTorrent = downloadpathmapping.ClientTorrent
	PathClientNZBFast = downloadpathmapping.ClientNzbfast
)

func LoadPathMap(ctx context.Context, catalog *ent.Client, client downloadpathmapping.Client) (pathmap.Map, error) {
	rows, err := catalog.DownloadPathMapping.Query().
		Where(downloadpathmapping.ClientEQ(client)).
		Order(ent.Asc(downloadpathmapping.FieldPosition)).All(ctx)
	if err != nil {
		return pathmap.Map{}, err
	}
	mappings := make([]pathmap.Mapping, 0, len(rows))
	for _, row := range rows {
		mappings = append(mappings, pathmap.Mapping{Remote: row.RemotePrefix, Local: row.LocalPrefix})
	}
	// Saved rows were validated; an invalid row fails closed.
	return pathmap.New(mappings)
}

// mappedNZBFast applies the NZBFast mappings, read from the catalog on each
// use so that a change on another node takes effect at once: the expected
// output directory is the remote form of the download root, and an
// observation's storage path is mapped to the local path.
type MappedNZBFast struct {
	*nzbfast.Client
	Catalog *ent.Client
}

func (c MappedNZBFast) Verify(ctx context.Context, downloadRoot string) error {
	return c.VerifyForCategory(ctx, nzbfast.Category, downloadRoot)
}

func (c MappedNZBFast) VerifyForCategory(ctx context.Context, category, downloadRoot string) error {
	paths, err := LoadPathMap(ctx, c.Catalog, PathClientNZBFast)
	if err != nil {
		return err
	}
	return c.Client.VerifyForCategory(ctx, category, paths.ToRemote(downloadRoot))
}

func (c MappedNZBFast) Observe(ctx context.Context, marker, knownID string) (nzbfast.Observation, error) {
	observation, err := c.Client.Observe(ctx, marker, knownID)
	if err != nil || observation.Storage == "" {
		return observation, err
	}
	paths, err := LoadPathMap(ctx, c.Catalog, PathClientNZBFast)
	if err != nil {
		return nzbfast.Observation{}, err
	}
	observation.Storage = paths.ToLocal(observation.Storage)
	return observation, nil
}

// blackholeDownloader answers the connection test and the free-space probe.
// The lifecycle never sends it client operations.
type blackholeDownloader struct {
	binding repo.BlackholeBinding
	owner   model.BlackholeOwner
}

func (c blackholeDownloader) CloseIdleConnections() {}

func (c blackholeDownloader) Version(context.Context) (string, error) {
	if c.owner != (model.BlackholeOwner{Node: c.binding.Node, Namespace: c.binding.Namespace}) {
		return "", ErrBlackholeOwner
	}
	for _, root := range []struct {
		path string
		pin  blackhole.FileID
	}{{c.binding.Watch, c.binding.WatchPin}, {c.binding.Completed, c.binding.CompletedPin}} {
		if pin, err := repo.PinBlackholeRoot(root.path); err != nil || pin != root.pin {
			return "", errors.New("blackhole folder missing or replaced")
		}
	}
	return "blackhole", nil
}

func (c blackholeDownloader) EnsureCategory(ctx context.Context, _ string) error {
	_, err := c.Version(ctx)
	return err
}

func (blackholeDownloader) Add(context.Context, qbittorrent.AddRequest) (string, error) {
	return "", ErrBlackholeClient
}

func (blackholeDownloader) List(context.Context, string, string) ([]qbittorrent.Torrent, error) {
	return nil, ErrBlackholeClient
}

func (blackholeDownloader) FreeSpace(context.Context) (qbittorrent.Space, error) {
	return qbittorrent.Space{}, ErrBlackholeClient
}

func (blackholeDownloader) Remove(context.Context, string, bool) error {
	return ErrBlackholeClient
}
