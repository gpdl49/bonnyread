package app

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/payload"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func (work attempt) torrentDownload(ctx context.Context, row *ent.Download) error {
	connection, err := work.app.torrentClient(ctx)
	if err != nil {
		return err
	}
	if connection == nil || connection.Target != work.job.Args.TorrentTarget {
		return work.torrentRetry(ctx, row, "torrent_client_configuration_changed", observationDelay)
	}
	if connection.Blackhole != nil {
		return work.blackholeDownload(ctx, row, connection)
	}
	client := torrentDownloadClient{adapter: connection.Adapter}
	if row.AddIntent {
		return work.observeTorrent(ctx, row, client)
	}

	data := []byte(row.NzbURL)
	if !qbittorrent.Magnet(row.NzbURL) {
		file, err := work.app.managed.FetchManagedPayload(ctx, row, true)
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
		reason, err := work.contentCheck(ctx, row, "movie", downloads.TorrentFiles(data), client.adapter.Caps())
		if err != nil {
			return err
		}
		if reason != "" {
			return work.recordAndFollow(ctx, row, nzbfast.Observation{Phase: "failed", Detail: reason}, nil, "", 0)
		}
	}
	if err := client.Verify(ctx, work.app.downloadDir); err != nil {
		return work.torrentRetry(ctx, row, "downloader_settings_unverified", observationDelay)
	}
	return work.sendDownload(ctx, row, client, data)
}

// torrentDownloadClient binds a torrent Client adapter (DLD-017) to the
// existing durable workflow contract.
type torrentDownloadClient struct {
	adapter dlclient.TorrentAdapter
}

var _ downloader = torrentDownloadClient{}

func (c torrentDownloadClient) Verify(ctx context.Context, _ string) error {
	return c.adapter.Prepare(ctx)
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
	ref, err := c.adapter.Add(ctx, dlclient.AddRequest{Marker: req.Marker, Payload: req.Payload})
	if errors.Is(err, dlclient.ErrRejected) {
		err = nzbfast.ErrRejected
	}
	return nzbfast.AddReceipt{ClientID: string(ref)}, err
}

func (c torrentDownloadClient) Observe(ctx context.Context, marker, hash string) (nzbfast.Observation, error) {
	found, err := c.adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeOurs, Ref: dlclient.ClientRef(hash), Marker: marker})
	if err != nil {
		return nzbfast.Observation{}, err
	}
	return torrentObservation(found, marker, hash), nil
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

func torrentObservation(found dlclient.Snapshot, marker, hash string) nzbfast.Observation {
	match, ambiguous := found.Match(dlclient.ClientRef(hash), marker)
	if ambiguous {
		return nzbfast.Observation{Phase: "submission_unknown", Detail: "ambiguous_torrent_marker"}
	}
	if match == nil {
		return nzbfast.Observation{Phase: "submission_unknown", Detail: "marker_absent"}
	}
	observation := nzbfast.Observation{Phase: "downloading", Detail: "torrent_pending", ClientID: string(match.Ref)}
	switch {
	case match.State == dlclient.StateChecking:
		observation.Detail = "torrent_checking"
	case match.State == dlclient.StateFailed:
		// The adapter classifies the client state (DLD-004, DLD-055).
		observation.Phase, observation.Detail = "failed", dlclient.ProblemCode(match.Detail)
	case match.Done:
		observation.Phase, observation.Detail = "importing", "torrent_complete"
		observation.Storage = match.OutputPath
	}
	return observation
}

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
