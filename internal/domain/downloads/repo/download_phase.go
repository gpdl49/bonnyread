package store

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/download"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/hook"
)

// ErrDownloadMoved is returned when a Download's compare-and-swap on
// (id, version, phase) affects no row: someone else moved it, so the caller
// discards its side effects (DLD-043).
var ErrDownloadMoved = errors.New("download changed concurrently")

// ErrDownloadTransition is returned for a phase or retention change that the
// state machines do not allow (DLD-042, DLD-045).
var ErrDownloadTransition = errors.New("download transition not allowed")

// DetailVanished is the typed reason of the vanish rule (DLD-039).
const DetailVanished = "vanished"

// Vanish thresholds (DLD-039): the item must be missing from at least this
// many consecutive complete snapshots spanning at least VanishSpan.
const (
	VanishPolls = 3
	VanishSpan  = 3 * time.Minute
)

type phasePair struct{ from, to download.Phase }

// phaseTransitions is the DLD-042 table. "any non-terminal → failed /
// abandoned" (user fail or ignore) is added by init.
var phaseTransitions = map[phasePair]bool{}

func init() {
	allow := func(from []download.Phase, to ...download.Phase) {
		for _, f := range from {
			for _, t := range to {
				phaseTransitions[phasePair{f, t}] = true
			}
		}
	}
	const (
		submitting  = download.PhaseSubmitting
		unknown     = download.PhaseSubmissionUnknown
		held        = download.PhaseDuplicateHeld
		downloading = download.PhaseDownloading
		extracting  = download.PhaseExtracting
		processing  = download.PhaseProcessing
		importing   = download.PhaseImporting
		blocked     = download.PhaseImportBlocked
		imported    = download.PhaseImported
		failed      = download.PhaseFailed
		abandoned   = download.PhaseAbandoned
	)
	type p = []download.Phase
	// First-live NZBFast reconciliation (DLD-014, DLD-036).
	allow(p{submitting, downloading, blocked}, unknown, held)
	allow(p{unknown, held}, downloading, importing, blocked, failed)
	allow(p{submitting, downloading}, importing, blocked)
	allow(p{blocked}, downloading)
	// Client lifecycle.
	allow(p{submitting}, downloading, failed, abandoned)
	allow(p{downloading}, extracting, processing, importing, failed, abandoned)
	allow(p{extracting}, processing, importing, failed, blocked)
	allow(p{processing}, importing, blocked, failed)
	allow(p{importing}, importing, imported, failed, blocked)
	allow(p{blocked}, importing, failed)
	// User fail or ignore from any non-terminal phase.
	for _, phase := range []download.Phase{submitting, unknown, held, downloading, extracting, processing, importing, blocked} {
		allow(p{phase}, failed, abandoned)
	}
	_ = imported
}

// DownloadPhaseAllowed reports whether DLD-042 allows a phase change. Any
// transition not in the table is rejected; staying in a phase is allowed
// only where the table lists it (importing → importing).
func DownloadPhaseAllowed(from, to download.Phase) bool {
	return phaseTransitions[phasePair{from, to}]
}

// DownloadRetentionAllowed reports whether DLD-045 allows a retention change.
// Retention moves independently of phase (DLD-041).
func DownloadRetentionAllowed(from, to download.Retention) bool {
	if from == to || to == download.RetentionVanished {
		return true
	}
	switch from {
	case download.RetentionNone:
		// Acknowledgement; a Usenet job removed straight after import or
		// failure may skip active.
		return to == download.RetentionActive || to == download.RetentionRemoved
	case download.RetentionActive:
		return to == download.RetentionSeeding || to == download.RetentionRemoved || to == download.RetentionNone
	case download.RetentionSeeding:
		// Only the seeding manager or a user action stops or removes.
		return to == download.RetentionStopped || to == download.RetentionRemoved
	case download.RetentionStopped:
		return to == download.RetentionRemoved || to == download.RetentionSeeding
	}
	return false
}

// TransitionDownload moves a Download from phase from to phase to as a
// compare-and-swap on (id, version, phase) that increments version
// (DLD-043). The caller enqueues the follow-up job in the same transaction.
func (tx *Tx) TransitionDownload(ctx context.Context, id string, version int64, from, to download.Phase, detail string) error {
	if !DownloadPhaseAllowed(from, to) {
		return fmt.Errorf("%w: %s → %s", ErrDownloadTransition, from, to)
	}
	_, err := tx.ChangeDownload(ctx, id, version, from, to, func(update *ent.DownloadUpdateOne) {
		if detail != "" {
			update.SetDetail(detail)
		}
	})
	return err
}

// ChangeDownload is the one compare-and-swap write of a Download's state
// (DLD-043). It updates the row only while it is still at (id, version,
// from), moves it to phase to, applies set (which may add predicates),
// increments version and returns the updated row. A change of phase must be
// allowed by DLD-042; from == to records an observation without a
// transition. A miss returns ErrDownloadMoved, and the caller rolls back so
// that its side effects are discarded. The caller enqueues the follow-up
// job in the same transaction.
func (tx *Tx) ChangeDownload(ctx context.Context, id string, version int64, from, to download.Phase, set func(*ent.DownloadUpdateOne)) (*ent.Download, error) {
	if from != to && !DownloadPhaseAllowed(from, to) {
		return nil, fmt.Errorf("%w: %s → %s", ErrDownloadTransition, from, to)
	}
	update := tx.Catalog.Download.UpdateOneID(id).
		Where(download.VersionEQ(version), download.PhaseEQ(from)).AddVersion(1)
	if from != to {
		update.SetPhase(to)
		if to == download.PhaseFailed {
			update.SetFailedAt(time.Now().UTC())
		}
	}
	if set != nil {
		set(update)
	}
	row, err := update.Save(ctx)
	if ent.IsNotFound(err) {
		return nil, ErrDownloadMoved
	}
	return row, err
}

// VanishDownload applies the DLD-039 vanish rule. A Download still in
// submitting or downloading becomes abandoned(vanished); one past
// downloading keeps its phase and sets retention=vanished. A terminal
// Download that was still held by the client also sets retention=vanished.
// No blocklist entry or search follows.
func (tx *Tx) VanishDownload(ctx context.Context, id string, version int64) error {
	row, err := tx.Catalog.Download.Get(ctx, id)
	if err != nil {
		return err
	}
	if row.Version != version {
		return ErrDownloadMoved
	}
	update := tx.Catalog.Download.Update().
		Where(download.IDEQ(id), download.VersionEQ(version), download.PhaseEQ(row.Phase)).
		SetAbsentPolls(0).ClearAbsentSince().AddVersion(1)
	switch row.Phase {
	case download.PhaseSubmitting, download.PhaseDownloading:
		update.SetPhase(download.PhaseAbandoned).SetDetail(DetailVanished).
			SetRetention(download.RetentionVanished).SetRetentionDetail(DetailVanished)
	default:
		update.SetRetention(download.RetentionVanished).SetRetentionDetail(DetailVanished)
	}
	n, err := update.Save(ctx)
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrDownloadMoved
	}
	return nil
}

// RecordDownloadAbsence records that a complete client snapshot taken at at
// lacked the Download's item (DLD-039; incomplete snapshots must not be
// recorded, DLD-020). Once the item has been missing from VanishPolls
// consecutive complete snapshots spanning VanishSpan, it applies
// VanishDownload in the same transaction and reports true. A Download whose
// retention is already vanished or removed is left alone.
func (tx *Tx) RecordDownloadAbsence(ctx context.Context, id string, version int64, at time.Time) (bool, error) {
	row, err := tx.Catalog.Download.Get(ctx, id)
	if err != nil {
		return false, err
	}
	if row.Version != version {
		return false, ErrDownloadMoved
	}
	if row.Retention == download.RetentionVanished || row.Retention == download.RetentionRemoved {
		return false, nil
	}
	since := at
	if row.AbsentSince != nil {
		since = *row.AbsentSince
	}
	polls := row.AbsentPolls + 1
	if polls >= VanishPolls && at.Sub(since) >= VanishSpan {
		return true, tx.VanishDownload(ctx, id, version)
	}
	// The counter is observation state: it does not bump version.
	n, err := tx.Catalog.Download.Update().
		Where(download.IDEQ(id), download.VersionEQ(version)).
		SetAbsentPolls(polls).SetAbsentSince(since).Save(ctx)
	if err != nil {
		return false, err
	}
	if n == 0 {
		return false, ErrDownloadMoved
	}
	return false, nil
}

// ClearDownloadAbsence resets the absence counter when a snapshot sees the
// item again. It does not bump version.
func (tx *Tx) ClearDownloadAbsence(ctx context.Context, id string) error {
	return tx.Catalog.Download.Update().Where(download.IDEQ(id), download.AbsentPollsGT(0)).
		SetAbsentPolls(0).ClearAbsentSince().Exec(ctx)
}

// newCatalog opens an ent client with the catalog's invariant hooks.
func newCatalog(options ...ent.Option) *ent.Client {
	client := ent.NewClient(options...)
	client.Download.Use(downloadPhaseHook)
	return client
}

// downloadPhaseHook rejects every phase write that DLD-042 does not allow,
// whichever writer makes it. Rewriting a Download's current phase is not a
// transition and passes.
func downloadPhaseHook(next ent.Mutator) ent.Mutator {
	return hook.DownloadFunc(func(ctx context.Context, m *ent.DownloadMutation) (ent.Value, error) {
		to, ok := m.Phase()
		if !ok || !m.Op().Is(ent.OpUpdate|ent.OpUpdateOne) {
			return next.Mutate(ctx, m)
		}
		ids, err := m.IDs(ctx)
		if err != nil {
			return nil, err
		}
		if len(ids) > 0 {
			rows, err := m.Client().Download.Query().Where(download.IDIn(ids...)).
				Select(download.FieldID, download.FieldPhase).All(ctx)
			if err != nil {
				return nil, err
			}
			for _, row := range rows {
				if row.Phase != to && !DownloadPhaseAllowed(row.Phase, to) {
					return nil, fmt.Errorf("%w: download %s %s → %s", ErrDownloadTransition, row.ID, row.Phase, to)
				}
			}
		}
		return next.Mutate(ctx, m)
	})
}
