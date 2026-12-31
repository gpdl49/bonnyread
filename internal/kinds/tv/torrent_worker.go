package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads/workflow"

	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"strings"
)

// downloadTVTorrent advances one TV torrent download through the client
// selected at grab (DLD-023). It mirrors the NZBFast TV worker: the add intent
// is committed before the only add, a committed intent is only observed, and
// a finished payload goes to the TV import planner, which places one library
// file for the Download's target (EVL-090).
func (work *DownloadAttempt) downloadTVTorrent(ctx context.Context, row *ent.Download) error {
	retry := func(detail string, delay time.Duration) error {
		phase, action := row.Phase, workflow.TVSubmitAction
		if row.AddIntent {
			action = workflow.TVObserveAction
			if phase == download.PhaseSubmitting {
				phase = download.PhaseSubmissionUnknown
			}
		}
		return work.RecordObservation(ctx, row, store.TVObservation{Phase: phase, Detail: detail}, action, delay)
	}
	connection, err := work.ports.TorrentClient(ctx)
	if err != nil {
		return err
	}
	if connection == nil || connection.Target != work.Job.Args.TorrentTarget || connection.Blackhole != nil {
		return work.ports.BlockClientSubmission(ctx, row)
	}
	client := downloads.TorrentDownloadClient{Adapter: connection.Adapter}
	if row.AddIntent {
		return work.observeTVTorrent(ctx, row, connection.Adapter)
	}
	if row.Edges.TvPack != nil {
		if err := work.validateTorrentPack(ctx, row); err != nil {
			return work.refuseTorrentPackSubmission(ctx, row, err)
		}
	}
	if err := client.Verify(ctx, ""); err != nil {
		return retry("downloader_settings_unverified", workflow.ObservationDelay)
	}
	found, err := client.Observe(ctx, row.ID, "")
	if err != nil {
		return retry("client_observation_unavailable", workflow.ObservationDelay)
	}
	if found.Phase != string(download.PhaseSubmissionUnknown) || found.Detail != "marker_absent" {
		// The client already has this marker. Spend the intent so that it is
		// never added again (DLD-014).
		var capture []func(context.Context, *store.Tx, *ent.Download) error
		if row.Edges.TvPack != nil && found.ClientID != "" {
			_, identity, err := packTorrentIdentity(row, nil, found.ClientID)
			if err != nil {
				return retry("ambiguous_torrent_marker", workflow.ObservationDelay)
			}
			capture = append(capture, identity)
		}
		claimed, err := work.ClaimIntent(ctx, row, capture...)
		if err != nil {
			return work.refuseTorrentPackSubmission(ctx, row, err)
		}
		claimed.Edges = row.Edges
		row = claimed
		return work.recordTVClient(ctx, row, found)
	}
	data := []byte(row.NzbURL)
	if !qbittorrent.Magnet(row.NzbURL) {
		fetchCtx, cancel := context.WithTimeout(ctx, FetchTimeout)
		defer cancel()
		data, err = work.search.managed.FetchManagedPayload(fetchCtx, &ent.Download{ReleaseID: row.ReleaseID, NzbURL: row.NzbURL}, true)
		if err != nil {
			if fetchCtx.Err() != nil {
				return err
			}
			if detail := PermanentFetchFailure(err); detail != "" {
				if detail != downloads.DetailReleaseUnavailable {
					detail = "torrent_fetch_unavailable"
				}
				return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: detail}, "", 0)
			}
			delay := workflow.ObservationDelay
			var upstream *acquisition.RequestError
			if errors.As(err, &upstream) {
				delay = max(delay, time.Until(upstream.RetryAt))
			}
			return retry("torrent_fetch_unavailable", delay)
		}
		caps := connection.Adapter.Caps()
		if row.Edges.TvPack != nil {
			caps.FileSelection = false
		}
		reason, err := work.ports.ContentCheck(ctx, row, "tv", downloads.TorrentFiles(data), caps)
		if err != nil {
			return err
		}
		if reason != "" {
			return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: reason}, "", 0)
		}
	}
	var capture []func(context.Context, *store.Tx, *ent.Download) error
	var hash string
	if row.Edges.TvPack != nil {
		var identity func(context.Context, *store.Tx, *ent.Download) error
		hash, identity, err = packTorrentIdentity(row, data, "")
		if err != nil {
			return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: "add_rejected"}, "", 0)
		}
		probe := downloads.WithTorrentSpace(ctx, work.downloadDir, func(context.Context) (*torrenttransport.Connection, error) {
			return connection, nil
		}, work.ports.AvailableBytes)
		capture = append(capture, func(ctx context.Context, tx *store.Tx, updated *ent.Download) error {
			if err := checkTorrentPackSpace(ctx, tx.Catalog, updated, downloads.TorrentSpace(probe)); err != nil {
				return err
			}
			return identity(ctx, tx, updated)
		})
	}
	claimed, err := work.ClaimIntent(ctx, row, capture...)
	if errors.Is(err, downloads.ErrMinimumFreeSpace) {
		return retry("download_space_insufficient", time.Minute)
	}
	if err != nil {
		return work.refuseTorrentPackSubmission(ctx, row, err)
	}
	claimed.Edges = row.Edges
	row = claimed
	if err := downloads.VerifyTorrentTarget(ctx, work.search.db.Catalog, row.TorrentTarget); errors.Is(err, downloads.ErrClientTargetChanged) {
		return work.ports.DeferClientSubmission(ctx, row, true)
	} else if err != nil {
		return err
	}
	receipt, err := client.Add(ctx, row.ID, data)
	switch {
	case errors.Is(err, nzbfast.ErrRejected):
		return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: "add_rejected"}, "", 0)
	case err != nil || row.Edges.TvPack != nil && receipt.ClientID != "" && !strings.EqualFold(receipt.ClientID, hash):
		return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseSubmissionUnknown, Detail: "add_response_unknown"}, workflow.TVObserveAction, 0)
	default:
		return work.RecordObservation(ctx, row, store.TVObservation{Phase: download.PhaseDownloading, Detail: "add_acknowledged",
			ClientID: receipt.ClientID}, workflow.TVObserveAction, 0)
	}
}

// observeTVTorrent observes a submitted TV torrent, runs the policy engine
// (DLD-051–DLD-057) and records the phase observation.
func (work *DownloadAttempt) observeTVTorrent(ctx context.Context, row *ent.Download, adapter dlclient.TorrentAdapter) error {
	known := row.ClientID
	pack := row.Edges.TvPack
	if pack != nil && known == "" {
		var err error
		known, err = downloads.TorrentAddIdentity(ctx, work.search.db.Catalog, row.ID)
		if err != nil {
			return err
		}
	}
	found, err := adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeOurs, Ref: dlclient.ClientRef(known), Marker: row.ID})
	if err != nil {
		phase := row.Phase
		if phase == download.PhaseSubmitting {
			phase = download.PhaseSubmissionUnknown
		}
		return work.RecordObservation(ctx, row, store.TVObservation{Phase: phase, Detail: "client_observation_unavailable"}, workflow.TVObserveAction, workflow.ObservationDelay)
	}
	observation := downloads.TorrentObservation(found, row.ID, known)
	if match, ambiguous := found.Match(dlclient.ClientRef(known), row.ID); match != nil && !ambiguous {
		if err := downloads.VerifyTorrentTarget(ctx, work.search.db.Catalog, row.TorrentTarget); errors.Is(err, downloads.ErrClientTargetChanged) {
			return work.ports.BlockClientSubmission(ctx, row)
		} else if err != nil {
			return err
		}
		updated, failure, err := work.ports.ApplyDownloadPolicy(ctx, row, downloads.TorrentPolicySubject(adapter, "tv"), match)
		if err != nil {
			return err
		}
		updated.Edges = row.Edges
		row = updated
		if pack != nil && observation.Phase != "failed" {
			if reason, failed := policy.Immediate(*match, match.Total > 0); failed {
				observation.Phase, observation.Detail = "failed", reason
				return work.recordTVClient(ctx, row, observation)
			}
		}
		if failure != nil && (pack != nil || observation.Phase == string(row.Phase)) {
			observation.Phase, observation.Detail = "failed", failure.Detail()
		}
		if failure == nil && (observation.Phase == string(row.Phase) || pack != nil && observation.Phase == "importing") {
			reason, err := work.ports.TorrentContentAfterMetadata(ctx, row, adapter, "tv", match)
			if err != nil {
				return err
			}
			if reason != "" {
				observation.Phase, observation.Detail = "failed", reason
			}
		}
	}
	return work.recordTVClient(ctx, row, observation)
}
