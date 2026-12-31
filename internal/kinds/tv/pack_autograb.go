package tv

import (
	"github.com/gpdl49/bonnyread/internal/domain/evaluation"
	tvcatalog "github.com/gpdl49/bonnyread/internal/kinds/tv/catalog"
	"github.com/gpdl49/bonnyread/internal/platform/notify/contract"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"

	"context"
	"errors"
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
func (s *Search) commitTVPackGrab(ctx context.Context, tx *store.Tx, snapshot *SeasonEvaluation, row *ent.Indexer, j *tvJudged) (*ent.Download, string, error) {
	// The pack's workers revalidate it by its managed result ID.
	if j.Release.Protocol != "" && j.Release.Protocol != model.ProtocolUsenet || managed.ManagedResultIndexer(j.Key) != row.ID {
		return nil, TVCommitUnsupported, nil
	}
	offer := snapshot.PackOffer(j.decision)
	if offer == nil {
		return nil, TVSlotNotAcquirable, nil
	}
	link, err := SafeNZBURL(row, j.Release.Download)
	if err != nil {
		return nil, evaluation.UntrustedNZBOrigin, nil
	}
	offer.PublishedAt = j.Release.PublishedAt
	offer.Seeders = j.Release.Attributes["seeders"]
	offer.Peers = j.Release.Attributes["peers"]
	pack, err := s.reservePackGrab(ctx, tx, 0, time.Time{}, "", model.Release{
		ID: j.Key, Title: j.Release.Title, SizeBytes: j.Release.Size, Protocol: model.ProtocolUsenet,
		NZBURL: link, Matched: true, Accepted: true, Reasons: j.decision.Reasons(), Metadata: evaluation.ReleaseMetadata(managed.WithEvaluationIndexer(j.Release, row), j.decision), TVPack: offer,
	})
	if errors.Is(err, ErrPackTargetsChanged) {
		return nil, "IncumbentChanged", nil
	}
	if errors.Is(err, tvcatalog.ErrTVPackCoveredGain) {
		return nil, tvcatalog.TVPackCoveredGain, nil
	}
	if code, err := ClaimRefusal(err, true); code != "" || err != nil {
		return nil, code, err
	}
	if offer.DroppedAtGrab {
		j.decision.Gain = nil
		for _, target := range offer.Targets {
			if target.Gain {
				j.decision.Gain = append(j.decision.Gain, target.Episode)
			}
		}
	}
	if err := PublishDownload(ctx, tx, pack, "created"); err != nil {
		return nil, "", err
	}
	if err := notifyPack(ctx, tx, pack.ID, contract.Grabbed, ""); err != nil {
		return nil, "", err
	}
	if _, err := s.db.Queue.InsertTx(ctx, tx.SQL, PackArgs{GrabID: pack.ID}, nil); err != nil {
		return nil, "", err
	}
	return pack, "", nil
}
