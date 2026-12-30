package app

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

func (work attempt) inspectDownloadImport(ctx context.Context, id, storage string) (placement.Effect, error) {
	if work.app.staged(storage) {
		return work.app.inspectStaged(ctx, id, storage)
	}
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
	if connection != nil && connection.Blackhole != nil && connection.Target == work.job.Args.TorrentTarget {
		source, err = roots.BlackholeEntry(connection.Blackhole.Completed, storage, id)
	} else {
		source, err = roots.TorrentFile(storage, qbittorrent.Category, id)
	}
	if err != nil {
		return placement.Effect{}, err
	}
	fingerprint, err := work.app.files.Inspect(ctx, source)
	return placement.Effect{ID: id, Source: source, Fingerprint: fingerprint}, err
}

var _ downloader = downloads.TorrentDownloadClient{}

// The workflow keeps its R8 job dispatch and kind-specific continuation.
func (work attempt) torrentDownload(ctx context.Context, row *ent.Download) error {
	service := downloads.NewSubmission(work.app.store, work.app.downloadDir, work.job.Args.TorrentTarget,
		work.app.blackholeOwner, work.fence, work.job.JobRow, observationDelay, work.app.torrentClient,
		func(ctx context.Context, row *ent.Download) ([]byte, error) {
			return work.app.managed.FetchManagedPayload(ctx, row, true)
		}, work.contentCheck,
		func(ctx context.Context, row *ent.Download, client downloads.TorrentDownloadClient, data []byte) error {
			return work.sendDownload(ctx, row, client, data)
		},
		work.observeTorrent,
		func(ctx context.Context, row *ent.Download, observation nzbfast.Observation, action string, delay time.Duration) error {
			return work.recordAndFollow(ctx, row, observation, nil, action, delay)
		}, work.recordObservation, work.blockClientSubmission, work.app.clock, work.app.downloadDegraded)
	return service.Run(ctx, row)
}
