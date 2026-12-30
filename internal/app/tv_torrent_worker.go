package app

import (
	"context"
	"errors"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// downloadTVTorrent advances one TV torrent download through the client
// selected at grab (DLD-023). It mirrors the NZBFast TV worker: the add intent
// is committed before the only add, a committed intent is only observed, and
// a finished payload goes to the TV import planner, which places one library
// file for the Download's target (EVL-090).
func (work attempt) downloadTVTorrent(ctx context.Context, row *ent.Download) error {
	retry := func(detail string, delay time.Duration) error {
		phase, action := row.Phase, tvSubmitAction
		if row.AddIntent {
			action = tvObserveAction
			if phase == download.PhaseSubmitting {
				phase = download.PhaseSubmissionUnknown
			}
		}
		return work.recordTV(ctx, row, store.TVObservation{Phase: phase, Detail: detail}, action, delay)
	}
	connection, err := work.app.torrentClient(ctx)
	if err != nil {
		return err
	}
	if connection == nil || connection.Target != work.job.Args.TorrentTarget || connection.Blackhole != nil {
		return work.blockClientSubmission(ctx, row)
	}
	client := downloads.TorrentDownloadClient{Adapter: connection.Adapter}
	if row.AddIntent {
		return work.observeTVTorrent(ctx, row, connection.Adapter)
	}
	if err := client.Verify(ctx, ""); err != nil {
		return retry("downloader_settings_unverified", observationDelay)
	}
	found, err := client.Observe(ctx, row.ID, "")
	if err != nil {
		return retry("client_observation_unavailable", observationDelay)
	}
	if found.Phase != string(download.PhaseSubmissionUnknown) || found.Detail != "marker_absent" {
		// The client already has this marker. Spend the intent so that it is
		// never added again (DLD-014).
		if row, err = work.claimTVIntent(ctx, row); err != nil {
			return err
		}
		return work.recordTVClient(ctx, row, found)
	}
	data := []byte(row.NzbURL)
	if !qbittorrent.Magnet(row.NzbURL) {
		fetchCtx, cancel := context.WithTimeout(ctx, tvFetchTimeout)
		defer cancel()
		data, err = work.app.managed.FetchManagedPayload(fetchCtx, &ent.Download{ReleaseID: row.ReleaseID, NzbURL: row.NzbURL}, true)
		if err != nil {
			if fetchCtx.Err() != nil {
				return err
			}
			if permanentTVFetchFailure(err) != "" {
				return work.recordTV(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: "torrent_fetch_unavailable"}, "", 0)
			}
			delay := observationDelay
			var upstream *acquisition.RequestError
			if errors.As(err, &upstream) {
				delay = max(delay, time.Until(upstream.RetryAt))
			}
			return retry("torrent_fetch_unavailable", delay)
		}
		reason, err := work.contentCheck(ctx, row, "tv", downloads.TorrentFiles(data), connection.Adapter.Caps())
		if err != nil {
			return err
		}
		if reason != "" {
			return work.recordTV(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: reason}, "", 0)
		}
	}
	if row, err = work.claimTVIntent(ctx, row); err != nil {
		return err
	}
	if err := downloads.VerifyTorrentTarget(ctx, work.app.store.Catalog, row.TorrentTarget); errors.Is(err, downloads.ErrClientTargetChanged) {
		return work.deferClientSubmission(ctx, row, true)
	} else if err != nil {
		return err
	}
	receipt, err := client.Add(ctx, row.ID, data)
	switch {
	case errors.Is(err, nzbfast.ErrRejected):
		return work.recordTV(ctx, row, store.TVObservation{Phase: download.PhaseFailed, Detail: "add_rejected"}, "", 0)
	case err != nil:
		return work.recordTV(ctx, row, store.TVObservation{Phase: download.PhaseSubmissionUnknown, Detail: "add_response_unknown"}, tvObserveAction, 0)
	default:
		return work.recordTV(ctx, row, store.TVObservation{Phase: download.PhaseDownloading, Detail: "add_acknowledged",
			ClientID: receipt.ClientID}, tvObserveAction, 0)
	}
}

// observeTVTorrent observes a submitted TV torrent, runs the policy engine
// (DLD-051–DLD-057) and records the phase observation.
func (work attempt) observeTVTorrent(ctx context.Context, row *ent.Download, adapter dlclient.TorrentAdapter) error {
	known := row.ClientID
	found, err := adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeOurs, Ref: dlclient.ClientRef(known), Marker: row.ID})
	if err != nil {
		phase := row.Phase
		if phase == download.PhaseSubmitting {
			phase = download.PhaseSubmissionUnknown
		}
		return work.recordTV(ctx, row, store.TVObservation{Phase: phase, Detail: "client_observation_unavailable"}, tvObserveAction, observationDelay)
	}
	observation := downloads.TorrentObservation(found, row.ID, known)
	if match, ambiguous := found.Match(dlclient.ClientRef(known), row.ID); match != nil && !ambiguous {
		if err := downloads.VerifyTorrentTarget(ctx, work.app.store.Catalog, row.TorrentTarget); errors.Is(err, downloads.ErrClientTargetChanged) {
			return work.blockClientSubmission(ctx, row)
		} else if err != nil {
			return err
		}
		updated, failure, err := work.applyDownloadPolicy(ctx, row, downloads.TorrentPolicySubject(adapter, "tv"), match)
		if err != nil {
			return err
		}
		row = updated
		if failure != nil && observation.Phase == string(row.Phase) {
			observation.Phase, observation.Detail = "failed", failure.Detail()
		}
		if failure == nil && observation.Phase == string(row.Phase) {
			reason, err := work.torrentContentAfterMetadata(ctx, row, adapter, "tv", match)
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
