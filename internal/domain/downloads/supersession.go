package downloads

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/downloadrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/blackholestate"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadevent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/downloadtarget"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

const (
	DetailSuperseded = "superseded"
	grabSupersedes   = "GrabSupersedes"
)

func IsReplacement(ctx context.Context, tx *store.Tx, id string) (bool, error) {
	return tx.Catalog.DownloadEvent.Query().Where(downloadevent.DownloadIDEQ(id), downloadevent.TypeEQ(grabSupersedes)).Exist(ctx)
}

var (
	ErrIncumbentChanged       = errors.New("the slot changed and its current download or file takes precedence")
	ErrPackPartialReplacement = errors.New("a running TV pack cannot give up only some of its episodes")
)

// GrabReplacement is the set of pending targets that a freshly evaluated
// upgrade can replace. Read and apply it in the same reservation transaction.
type GrabReplacement struct {
	targets []*ent.DownloadTarget
}

func InspectGrabReplacement(ctx context.Context, tx *store.Tx, candidate string, slots ...int64) (GrabReplacement, error) {
	replacement, dropped, err := PlanGrabReplacement(ctx, tx, candidate, slots...)
	if err != nil {
		return GrabReplacement{}, err
	}
	for _, slot := range slots {
		if reason := dropped[slot]; reason != nil {
			return GrabReplacement{}, reason
		}
	}
	return replacement, nil
}

// PlanGrabReplacement also reports slots the old worker owns past the
// replacement boundary. A pack may reserve its remaining targets.
func PlanGrabReplacement(ctx context.Context, tx *store.Tx, candidate string, slots ...int64) (GrabReplacement, map[int64]error, error) {
	rows, err := tx.Catalog.DownloadTarget.Query().Where(downloadrow.InFlightTargets(slots...)).
		WithDownload(func(q *ent.DownloadQuery) { q.WithTvPack() }).
		Order(downloadtarget.ByDownloadID(), downloadtarget.ByID()).All(ctx)
	if err != nil {
		return GrabReplacement{}, nil, err
	}
	dropped := make(map[int64]error)
	var replacement GrabReplacement
	for _, target := range rows {
		old := target.Edges.Download
		if old.ReleaseID == candidate {
			continue
		}
		switch old.Phase {
		case download.PhaseSubmitting, download.PhaseDownloading:
		default:
			dropped[target.ItemSlotID] = ErrIncumbentChanged
			continue
		}
		if old.TorrentTarget != "" && old.AddIntent {
			blackhole, err := tx.Catalog.BlackholeState.Query().Where(blackholestate.DownloadIDEQ(old.ID)).Exist(ctx)
			if err != nil {
				return GrabReplacement{}, nil, err
			}
			if blackhole {
				// A published blackhole torrent has no cancellable client
				// item or seeding-manager ownership.
				dropped[target.ItemSlotID] = ErrIncumbentChanged
				continue
			}
		}
		if old.Edges.TvPack != nil {
			remaining, err := tx.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(old.ID),
				downloadtarget.OutcomeEQ(downloadtarget.OutcomePending), downloadtarget.ItemSlotIDNotIn(slots...)).Exist(ctx)
			if err != nil {
				return GrabReplacement{}, nil, err
			}
			if remaining {
				dropped[target.ItemSlotID] = ErrPackPartialReplacement
				continue
			}
		}
		replacement.targets = append(replacement.targets, target)
	}
	replacement.targets = slices.DeleteFunc(replacement.targets, func(target *ent.DownloadTarget) bool {
		return dropped[target.ItemSlotID] != nil
	})
	return replacement, dropped, nil
}

func (r GrabReplacement) TargetIDs() []int64 {
	ids := make([]int64, 0, len(r.targets))
	for _, target := range r.targets {
		ids = append(ids, target.ID)
	}
	return ids
}

// Apply settles only the selected targets and hands a wholly replaced
// download to the existing cleanup or seeding workers. No network calls run
// here. The caller must roll back if any part of the reservation fails.
func (r GrabReplacement) Apply(ctx context.Context, tx *store.Tx, replacement *ent.Download,
	dispose func(context.Context, *store.Tx, *ent.Download) error) error {
	if len(r.targets) == 0 {
		return nil
	}
	reserved, err := tx.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(replacement.ID),
		downloadtarget.OutcomeEQ(downloadtarget.OutcomePending)).
		Select(downloadtarget.FieldItemSlotID).All(ctx)
	if err != nil {
		return err
	}
	for _, target := range r.targets {
		if !slices.ContainsFunc(reserved, func(t *ent.DownloadTarget) bool { return t.ItemSlotID == target.ItemSlotID }) {
			return downloadrow.ErrDownloadMoved
		}
	}
	data, err := json.Marshal(map[string]string{"replacementDownloadId": replacement.ID, "replacementReleaseTitle": replacement.ReleaseTitle})
	if err != nil {
		return err
	}
	for _, target := range r.targets {
		n, err := tx.Catalog.DownloadTarget.Update().Where(downloadtarget.IDEQ(target.ID),
			downloadtarget.OutcomeEQ(downloadtarget.OutcomePending)).
			SetOutcome(downloadtarget.OutcomeSuperseded).SetReplacementTitle(replacement.ReleaseTitle).Save(ctx)
		if err != nil {
			return err
		}
		if n != 1 {
			return downloadrow.ErrDownloadMoved
		}
	}
	for i, target := range r.targets {
		old := target.Edges.Download
		if i > 0 && r.targets[i-1].DownloadID == old.ID {
			continue
		}
		err := r.finish(ctx, tx, old, replacement, data, dispose)
		if err != nil {
			return err
		}
	}
	return nil
}

func (r GrabReplacement) finish(ctx context.Context, tx *store.Tx, old, replacement *ent.Download, data []byte,
	dispose func(context.Context, *store.Tx, *ent.Download) error) error {
	pending, err := tx.Catalog.DownloadTarget.Query().Where(downloadtarget.DownloadIDEQ(old.ID),
		downloadtarget.OutcomeEQ(downloadtarget.OutcomePending)).Exist(ctx)
	if err != nil {
		return err
	}
	if pending && old.Edges.TvPack != nil {
		return downloadrow.ErrDownloadMoved
	}
	phase := old.Phase
	if !pending {
		phase = download.PhaseAbandoned
	}
	updated, err := downloadrow.ChangeDownload(ctx, tx.Catalog, old.ID, old.Version, old.Phase, phase, func(u *ent.DownloadUpdateOne) {
		if !pending {
			u.SetDetail(DetailSuperseded)
		}
	})
	if err != nil {
		return err
	}
	if err := tx.Catalog.DownloadEvent.Create().SetDownloadID(old.ID).SetType("superseded").
		SetReason(DetailSuperseded).SetData(data).Exec(ctx); err != nil {
		return err
	}
	supersedes, err := json.Marshal(map[string]string{"download_id": old.ID})
	if err != nil {
		return err
	}
	if err := tx.Catalog.DownloadEvent.Create().SetDownloadID(replacement.ID).SetType(grabSupersedes).
		SetReason(DetailSuperseded).SetData(supersedes).Exec(ctx); err != nil {
		return err
	}
	kind := "download"
	tv, err := tx.Catalog.Download.Query().Where(download.IDEQ(old.ID), downloadrow.TargetsItemKind(item.KindEpisode)).Exist(ctx)
	if err != nil {
		return err
	}
	if tv {
		kind = "tv_download"
	}
	if err := store.PublishChange(ctx, tx, "activity", kind, old.ID, "superseded", updated.Version); err != nil {
		return err
	}
	if pending {
		return nil
	}
	return dispose(ctx, tx, updated)
}
