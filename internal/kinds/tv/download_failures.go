package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"context"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// tvPolicyFailed runs the failure handler when a policy failed a TV
// download; other TV failures keep their existing handling.
func (work *DownloadAttempt) policyFailure(ctx context.Context, tx *store.Tx, row *ent.Download) (bool, error) {
	options, fromPolicy, err := downloads.PolicyFailOptions(ctx, tx, row.ID, row.Detail)
	if err != nil || !fromPolicy {
		return false, err
	}
	subject := downloads.NZBFastPolicySubject("tv")
	if work.Job.Args.TorrentTarget != "" {
		subject = downloads.PolicySubject{Caps: dlclient.Caps{Protocol: dlclient.Torrent}, ClientID: downloads.PolicyClientTorrent, MediaKind: "tv"}
	}
	return true, work.ports.PolicyFailed(ctx, tx, row, subject, row.Detail, options)
}
