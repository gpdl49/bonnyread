package torrent

import (
	"context"
	"errors"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/transmission"
	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

type Downloader interface {
	Version(context.Context) (string, error)
	EnsureCategory(context.Context, string) error
	// Add returns the info hash when the client reports it.
	Add(context.Context, qbittorrent.AddRequest) (string, error)
	List(context.Context, string, string) ([]qbittorrent.Torrent, error)
	FreeSpace(context.Context) (qbittorrent.Space, error)
	Remove(context.Context, string, bool) error
	CloseIdleConnections()
}

// BlackholeMode opens a bound local worker instead of an HTTP transport.
const BlackholeMode qbittorrent.AuthMode = "blackhole"

var ErrBlackholeClient = errors.New("a torrent blackhole has no client API")

type factory func(qbittorrent.Config, string) (Downloader, error)

// Transports holds the built-in torrent transport registrations.
type Transports struct {
	modes map[qbittorrent.AuthMode]factory
}

func NewTransports() *Transports {
	return &Transports{modes: map[qbittorrent.AuthMode]factory{
		DelugeMode: func(config qbittorrent.Config, _ string) (Downloader, error) {
			return NewDelugeDownloader(config)
		},
		RTorrentMode:     NewRTorrentDownloader,
		TransmissionMode: newTransmissionDownloader,
	}}
}

func (r *Transports) Open(config qbittorrent.Config, root string) (Downloader, error) {
	if config.Mode == BlackholeMode {
		return nil, ErrBlackholeClient
	}
	metrics.Secrets.Add(config.Secret)
	if open := r.modes[config.Mode]; open != nil {
		return open(config, root)
	}
	client, err := qbittorrent.New(config)
	if err != nil {
		return nil, err
	}
	return WebAPIDownloader{client}, nil
}

func newTransmissionDownloader(config qbittorrent.Config, _ string) (Downloader, error) {
	// An empty secret means "not configured" to the settings store, so the
	// managed client requires RPC authentication.
	if config.User == "" || config.Secret == "" {
		return nil, transmission.ErrConfig
	}
	client, err := transmission.New(transmission.Config{URL: config.URL, User: config.User, Secret: config.Secret})
	if err != nil {
		return nil, err
	}
	return transmissionDownloader{client}, nil
}
