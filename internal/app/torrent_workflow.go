package app

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"time"

	"github.com/gpdl49/bonnyread/internal/acquisition"
	"github.com/gpdl49/bonnyread/internal/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/nzbfast"
	"github.com/gpdl49/bonnyread/internal/placement"
	"github.com/gpdl49/bonnyread/internal/store/ent"
)

func (work attempt) torrentDownload(ctx context.Context, row *ent.Download) error {
	connection, err := work.app.torrentClient(ctx)
	if err != nil {
		return err
	}
	if connection == nil || connection.target != work.job.Args.TorrentTarget {
		return work.torrentRetry(ctx, row, "torrent_client_configuration_changed", observationDelay)
	}
	client := torrentDownloadClient{transport: connection.client, root: work.app.downloadDir}
	if row.AddIntent {
		return work.observe(ctx, row, client)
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

// torrentDownloadClient binds WebAPI operations to this download root and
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
	input := qbittorrent.AddRequest{Category: qbittorrent.Category, SavePath: c.savePath(marker)}
	const magnetPrefix = "magnet:?"
	if len(data) >= len(magnetPrefix) && bytes.EqualFold(data[:len(magnetPrefix)], []byte(magnetPrefix)) {
		input.URL = string(data)
	} else {
		input.File = data
	}
	err := c.transport.Add(ctx, input)
	if errors.Is(err, qbittorrent.ErrRejected) || errors.Is(err, qbittorrent.ErrConfig) {
		err = nzbfast.ErrRejected
	}
	return nzbfast.AddReceipt{}, err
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
	var match *qbittorrent.Torrent
	for i := range torrents {
		item := &torrents[i]
		if item.Category != qbittorrent.Category || filepath.Clean(item.SavePath) != savePath || (hash != "" && hash != item.Hash) {
			continue
		}
		if match != nil {
			return nzbfast.Observation{Phase: "submission_unknown", Detail: "ambiguous_torrent_marker"}
		}
		match = item
	}
	if match == nil {
		return nzbfast.Observation{Phase: "submission_unknown", Detail: "marker_absent"}
	}
	observation := nzbfast.Observation{Phase: "downloading", Detail: "torrent_pending", ClientID: match.Hash}
	switch match.Status() {
	case qbittorrent.Checking:
		observation.Detail = "torrent_checking"
	case qbittorrent.Failed:
		observation.Phase, observation.Detail = "failed", "torrent_client_error"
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
	})
	if !ok {
		return placement.Effect{}, errors.New("torrent payload inspection is unavailable")
	}
	source, err := roots.TorrentFile(storage, qbittorrent.Category, id)
	if err != nil {
		return placement.Effect{}, err
	}
	fingerprint, err := work.app.files.Inspect(ctx, source)
	return placement.Effect{ID: id, Source: source, Fingerprint: fingerprint}, err
}
