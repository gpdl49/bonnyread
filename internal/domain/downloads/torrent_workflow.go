package downloads

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/payload"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func (work *Submission) Run(ctx context.Context, row *ent.Download) error {
	connection, err := work.connection(ctx)
	if err != nil {
		return err
	}
	if connection == nil || connection.Target != work.target {
		return work.blockTarget(ctx, row)
	}
	if connection.Blackhole != nil {
		return work.blackholeDownload(ctx, row, connection)
	}
	client := TorrentDownloadClient{Adapter: connection.Adapter}
	if row.AddIntent {
		return work.observe(ctx, row, client)
	}

	data := []byte(row.NzbURL)
	if !qbittorrent.Magnet(row.NzbURL) {
		file, err := work.fetch(ctx, row)
		if err != nil {
			if ReleaseUnavailable(err) {
				return work.record(ctx, row, nzbfast.Observation{Phase: "failed", Detail: DetailReleaseUnavailable}, "", 0)
			}
			delay := work.poll
			var upstream *acquisition.RequestError
			if errors.As(err, &upstream) {
				if upstream.Class == "auth" || upstream.Class == "definition" {
					return work.record(ctx, row, nzbfast.Observation{Phase: "failed", Detail: "torrent_fetch_unavailable"}, "", 0)
				}
				delay = max(delay, time.Until(upstream.RetryAt))
			}
			return work.retry(ctx, row, "torrent_fetch_unavailable", delay)
		}
		data = file
		reason, err := work.content(ctx, row, "movie", TorrentFiles(data), client.Adapter.Caps())
		if err != nil {
			return err
		}
		if reason != "" {
			return work.record(ctx, row, nzbfast.Observation{Phase: "failed", Detail: reason}, "", 0)
		}
	}
	if err := VerifyTorrentTarget(ctx, work.store.Catalog, row.TorrentTarget); errors.Is(err, ErrClientTargetChanged) {
		return work.blockTarget(ctx, row)
	} else if err != nil {
		return err
	}
	if err := client.Verify(ctx, work.root); err != nil {
		return work.retry(ctx, row, "downloader_settings_unverified", work.poll)
	}
	return work.send(ctx, row, client, data)
}

// TorrentDownloadClient binds a torrent Client adapter (DLD-017) to the
// existing durable workflow contract.
type TorrentDownloadClient struct {
	Adapter dlclient.TorrentAdapter
}

func (c TorrentDownloadClient) Verify(ctx context.Context, _ string) error {
	return c.Adapter.Prepare(ctx)
}

func (c TorrentDownloadClient) Add(ctx context.Context, marker string, data []byte) (nzbfast.AddReceipt, error) {
	fetched, err := payload.FromFetched(model.ProtocolTorrent, data)
	if err != nil {
		return nzbfast.AddReceipt{}, nzbfast.ErrRejected
	}
	return c.AddPayload(ctx, payload.AddRequest{Marker: marker, Payload: fetched})
}

// AddPayload sends a typed payload (DLD-019). Only torrent payloads reach the
// torrent client; any other kind, including inactive DDL link groups, is a
// rejected add and never a client call.
func (c TorrentDownloadClient) AddPayload(ctx context.Context, req payload.AddRequest) (nzbfast.AddReceipt, error) {
	ref, err := c.Adapter.Add(ctx, dlclient.AddRequest{Marker: req.Marker, Payload: req.Payload})
	if errors.Is(err, dlclient.ErrRejected) {
		err = nzbfast.ErrRejected
	}
	return nzbfast.AddReceipt{ClientID: string(ref)}, err
}

func (c TorrentDownloadClient) Observe(ctx context.Context, marker, hash string) (nzbfast.Observation, error) {
	found, err := c.Adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeOurs, Ref: dlclient.ClientRef(hash), Marker: marker})
	if err != nil {
		return nzbfast.Observation{}, err
	}
	return TorrentObservation(found, marker, hash), nil
}

func (work *Submission) retry(ctx context.Context, row *ent.Download, detail string, delay time.Duration) error {
	phase, action := string(row.Phase), "submit"
	if row.AddIntent {
		action = "observe"
		if phase == "submitting" {
			phase = "submission_unknown"
		}
	}
	return work.record(ctx, row, nzbfast.Observation{Phase: phase, Detail: detail}, action, delay)
}

func TorrentObservation(found dlclient.Snapshot, marker, hash string) nzbfast.Observation {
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

// TorrentAddIdentityEvent is written with the torrent pack's durable add intent.
const TorrentAddIdentityEvent = "torrent_add_identity"

func TorrentAddIdentity(ctx context.Context, catalog *ent.Client, id string) (string, error) {
	event, err := catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(id),
		downloadevent.TypeEQ(TorrentAddIdentityEvent)).Only(ctx)
	if ent.IsNotFound(err) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if event.Reason == nil {
		return "", nil
	}
	return *event.Reason, nil
}
