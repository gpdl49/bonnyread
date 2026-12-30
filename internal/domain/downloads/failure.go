package downloads

import (
	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/policy"
	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blocklist"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
)

// failureClient says which client holds a failed Download.
type FailureClient struct {
	Torrent, Blackhole bool
	// torrentTarget fills in a torrent row that does not record its client.
	TorrentTarget string
}

type Failures struct {
	db          *store.Store
	enqueueSeed func(context.Context, *store.Tx, *ent.Download, time.Duration) error
}

func NewFailures(db *store.Store, enqueueSeed func(context.Context, *store.Tx, *ent.Download, time.Duration) error) *Failures {
	return &Failures{db: db, enqueueSeed: enqueueSeed}
}

// FailDownload applies the DLD-089 options to a Download that the caller has
// moved to failed, in the same transaction: the blocklist entry, the torrent
// client disposition and the redownload. NZBFast removal is planned by
// planFailedUsenetCleanup (DLD-104).
func (f *Failures) FailDownload(ctx context.Context, tx *store.Tx, row *ent.Download, client FailureClient, reason string, options policy.ActionParams) error {
	if !client.Torrent && reason == nzbfast.DetailEncrypted {
		if err := tx.Catalog.DownloadEvent.Create().SetDownloadID(row.ID).SetType("failed").SetReason(reason).Exec(ctx); err != nil {
			return err
		}
	}
	now := time.Now().UTC()
	if options.Blocklist {
		protocol := blocklist.ProtocolUsenet
		if client.Torrent {
			protocol = blocklist.ProtocolTorrent
		}
		if err := BlocklistRelease(ctx, tx, row, reason, protocol, KnownPublic(row.Private), now); err != nil {
			return err
		}
	}
	update := tx.Catalog.Download.UpdateOneID(row.ID).SetFailedAt(now)
	seed := false
	if client.Torrent && row.ClientID != "" && !client.Blackhole {
		// The torrent stays with the seeding manager, which applies any
		// removal (DLD-058, DLD-089 step 3).
		update.SetRetention(download.RetentionSeeding)
		if removal := RemovalFor(options.ClientDisposition); removal != nil {
			update.SetRemoval(*removal).SetRetentionDetail(RetentionFailureRemoval)
		} else {
			update.SetRetentionDetail(RetentionKeptFailure)
		}
		if row.TorrentTarget == "" && client.TorrentTarget != "" {
			update.SetTorrentTarget(client.TorrentTarget)
		}
		seed = true
	}
	updated, err := update.Save(ctx)
	if err != nil {
		return err
	}
	if seed {
		if err := f.enqueueSeed(ctx, tx, updated, 0); err != nil {
			return err
		}
	}
	if options.Search {
		return f.RedownloadTargets(ctx, tx, row.ID, now)
	}
	return nil
}

func (f *Failures) RedownloadTargets(ctx context.Context, tx *store.Tx, id string, now time.Time) error {
	return RequestTargetRedownloads(ctx, f.db, tx, id, now)
}
