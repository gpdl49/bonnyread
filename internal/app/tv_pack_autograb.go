package app

import (
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

// commitTVPackGrab commits a season pack or multi-episode release that TV
// selection chose (EVL-093, D30). The pack becomes one Download whose
// targets are exactly its gain episodes (EVL-090), with no season search or
// requester, and its submission is queued in the grab transaction. Packs are
// Usenet only. A refusal returns a code so selection can fall back.
func (app *App) commitTVPackGrab(ctx context.Context, tx *store.Tx, snapshot *tvSeasonEvaluation, row *ent.Indexer, j *tvJudged) (*ent.Download, string, error) {
	// The pack's workers revalidate it by its managed result ID.
	if j.release.Protocol != "" && j.release.Protocol != model.ProtocolUsenet || managed.ManagedResultIndexer(j.key) != row.ID {
		return nil, TVCommitUnsupported, nil
	}
	offer := snapshot.packOffer(j.decision)
	if offer == nil {
		return nil, TVSlotNotAcquirable, nil
	}
	link, err := safeTVNZBURL(row, j.release.Download)
	if err != nil {
		return nil, UntrustedNZBOrigin, nil
	}
	offer.PublishedAt = j.release.PublishedAt
	offer.Seeders = j.release.Attributes["seeders"]
	offer.Peers = j.release.Attributes["peers"]
	pack, err := tx.ClaimTVPackGrab(ctx, 0, time.Time{}, "", model.Release{
		ID: j.key, Title: j.release.Title, SizeBytes: j.release.Size, Protocol: model.ProtocolUsenet,
		NZBURL: link, Matched: true, Accepted: true, Reasons: j.decision.Reasons(), TVPack: offer,
	})
	if code, err := tvClaimRefusal(err, true); code != "" || err != nil {
		return nil, code, err
	}
	if err := app.captureNZBFastTarget(ctx, tx, pack); err != nil {
		return nil, "", err
	}
	if err := publishTVDownload(ctx, tx, pack, "created"); err != nil {
		return nil, "", err
	}
	if _, err := app.store.Queue.InsertTx(ctx, tx.SQL, tvPackArgs{GrabID: pack.ID}, nil); err != nil {
		return nil, "", err
	}
	return pack, "", nil
}
