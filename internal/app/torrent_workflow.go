package app

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/downloads/payload"
	"github.com/gpdl49/bonnyread/internal/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/nzbfast"
	"github.com/gpdl49/bonnyread/internal/placement"
	"github.com/gpdl49/bonnyread/internal/store/ent"
	"github.com/gpdl49/bonnyread/internal/store/model"
)

func (work attempt) torrentDownload(ctx context.Context, row *ent.Download) error {
	connection, err := work.app.torrentClient(ctx)
	if err != nil {
		return err
	}
	if connection == nil || connection.target != work.job.Args.TorrentTarget {
		return work.torrentRetry(ctx, row, "torrent_client_configuration_changed", observationDelay)
	}
	if connection.blackhole != nil {
		return work.blackholeDownload(ctx, row, connection)
	}
	client := torrentDownloadClient{transport: connection.client, root: work.app.downloadDir}
	if row.AddIntent {
		return work.observeTorrent(ctx, row, client)
	}

	data := []byte(row.NzbURL)
	if !qbittorrent.Magnet(row.NzbURL) {
		file, err := work.app.fetchManagedPayload(ctx, row, true)
		if err != nil {
			delay := observationDelay
			var upstream *acquisition.RequestError
			if errors.As(err, &upstream) {
				if upstream.Class == "auth" || upstream.Class == "definition" {
					return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "failed", Detail: "torrent_fetch_unavailable"}, nil, "", 0)
				}
				delay = max(delay, time.Until(upstream.RetryAt))
			}
			return work.torrentRetry(ctx, row, "torrent_fetch_unavailable", delay)
		}
		data = file
	}
	if err := client.Verify(ctx, work.app.downloadDir); err != nil {
		return work.torrentRetry(ctx, row, "downloader_settings_unverified", observationDelay)
	}
	return work.sendDownload(ctx, row, client, data)
}

// torrentDownloadClient binds client operations to this download root and
// translates their results to the existing durable workflow contract.
type torrentDownloadClient struct {
	transport torrentDownloader
	root      string
}

var _ downloader = torrentDownloadClient{}

func (c torrentDownloadClient) Verify(ctx context.Context, _ string) error {
	return c.transport.EnsureCategory(ctx, qbittorrent.Category)
}

func (c torrentDownloadClient) Add(ctx context.Context, marker string, data []byte) (nzbfast.AddReceipt, error) {
	fetched, err := payload.FromFetched(model.ProtocolTorrent, data)
	if err != nil {
		return nzbfast.AddReceipt{}, nzbfast.ErrRejected
	}
	return c.AddPayload(ctx, payload.AddRequest{Marker: marker, Payload: fetched})
}

// AddPayload sends a typed payload (DLD-019). Only torrent payloads reach the
// torrent client; any other kind, including inactive DDL link groups, is a
// rejected add and never a client call.
func (c torrentDownloadClient) AddPayload(ctx context.Context, req payload.AddRequest) (nzbfast.AddReceipt, error) {
	input := qbittorrent.AddRequest{Category: qbittorrent.Category, SavePath: c.savePath(req.Marker)}
	switch p := req.Payload.(type) {
	case payload.Magnet:
		input.URL = p.URI.Reveal()
	case payload.TorrentFile:
		input.File = p.Metainfo.Bytes()
	default:
		return nzbfast.AddReceipt{}, nzbfast.ErrRejected
	}
	hash, err := c.transport.Add(ctx, input)
	if errors.Is(err, qbittorrent.ErrRejected) || errors.Is(err, qbittorrent.ErrConfig) {
		err = nzbfast.ErrRejected
	}
	return nzbfast.AddReceipt{ClientID: hash}, err
}

func (c torrentDownloadClient) Observe(ctx context.Context, marker, hash string) (nzbfast.Observation, error) {
	found, err := c.transport.List(ctx, qbittorrent.Category, hash)
	if err != nil {
		return nzbfast.Observation{}, err
	}
	return torrentObservation(found, c.savePath(marker), hash), nil
}

func (c torrentDownloadClient) savePath(marker string) string {
	return filepath.Join(c.root, qbittorrent.Category, marker)
}

func (work attempt) torrentRetry(ctx context.Context, row *ent.Download, detail string, delay time.Duration) error {
	phase, action := string(row.Phase), "submit"
	if row.AddIntent {
		action = "observe"
		if phase == "submitting" {
			phase = "submission_unknown"
		}
	}
	return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: phase, Detail: detail}, nil, action, delay)
}

func torrentObservation(torrents []qbittorrent.Torrent, savePath, hash string) nzbfast.Observation {
	match, ambiguous := matchTorrent(torrents, savePath, hash)
	if ambiguous {
		return nzbfast.Observation{Phase: "submission_unknown", Detail: "ambiguous_torrent_marker"}
	}
	if match == nil {
		return nzbfast.Observation{Phase: "submission_unknown", Detail: "marker_absent"}
	}
	observation := nzbfast.Observation{Phase: "downloading", Detail: "torrent_pending", ClientID: match.Hash}
	switch match.Status() {
	case qbittorrent.Checking:
		observation.Detail = "torrent_checking"
	case qbittorrent.Failed:
		// The adapter classifies the client state (DLD-004, DLD-055).
		observation.Phase, observation.Detail = "failed", match.Problem()
	case qbittorrent.Complete:
		observation.Phase, observation.Detail = "importing", "torrent_complete"
		observation.Storage = match.ContentPath
	}
	return observation
}

func (work attempt) inspectDownloadImport(ctx context.Context, id, storage string) (placement.Effect, error) {
	if work.job.Args.TorrentTarget == "" {
		return work.inspectImportPayload(ctx, id, storage)
	}
	roots, ok := work.app.files.(interface {
		TorrentFile(string, string, string) (string, error)
		BlackholeEntry(string, string, string) (string, error)
	})
	if !ok {
		return placement.Effect{}, errors.New("torrent payload inspection is unavailable")
	}
	connection, err := work.app.torrentClient(ctx)
	if err != nil {
		return placement.Effect{}, err
	}
	var source string
	if connection != nil && connection.blackhole != nil && connection.target == work.job.Args.TorrentTarget {
		source, err = roots.BlackholeEntry(connection.blackhole.Completed, storage, id)
	} else {
		source, err = roots.TorrentFile(storage, qbittorrent.Category, id)
	}
	if err != nil {
		return placement.Effect{}, err
	}
	fingerprint, err := work.app.files.Inspect(ctx, source)
	return placement.Effect{ID: id, Source: source, Fingerprint: fingerprint}, err
}
