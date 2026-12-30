package downloadrow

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

// TransitionDownload moves a Download from phase from to phase to as a
// compare-and-swap on (id, version, phase) that increments version
// (DLD-043). The caller enqueues the follow-up job in the same transaction.
func TransitionDownload(ctx context.Context, catalog *ent.Client, id string, version int64, from, to download.Phase, detail string) error {
	if !DownloadPhaseAllowed(from, to) {
		return fmt.Errorf("%w: %s → %s", ErrDownloadTransition, from, to)
	}
	_, err := ChangeDownload(ctx, catalog, id, version, from, to, func(update *ent.DownloadUpdateOne) {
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
func ChangeDownload(ctx context.Context, catalog *ent.Client, id string, version int64, from, to download.Phase, set func(*ent.DownloadUpdateOne)) (*ent.Download, error) {
	if from != to && !DownloadPhaseAllowed(from, to) {
		return nil, fmt.Errorf("%w: %s → %s", ErrDownloadTransition, from, to)
	}
	update := catalog.Download.UpdateOneID(id).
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

// PhaseHook validates and timestamps phase transitions, including staged
// work that does not go through ChangeDownload. It also starts the cleanup
// clock when a removal is requested and preserves it on retries.
func PhaseHook(next ent.Mutator) ent.Mutator {
	return hook.DownloadFunc(func(ctx context.Context, m *ent.DownloadMutation) (ent.Value, error) {
		now := time.Now().UTC()
		if m.Op().Is(ent.OpCreate) {
			if _, set := m.PhaseEnteredAt(); !set {
				m.SetPhaseEnteredAt(now)
			}
			if _, removal := m.Removal(); removal {
				m.SetCleanupPendingSince(now)
			}
			return next.Mutate(ctx, m)
		}
		to, phaseSet := m.Phase()
		_, removalSet := m.Removal()
		retention, _ := m.Retention()
		if m.RemovalCleared() || retention == download.RetentionRemoved || retention == download.RetentionVanished {
			m.ClearCleanupPendingSince()
			removalSet = false
		}
		if !m.Op().Is(ent.OpUpdate|ent.OpUpdateOne) || !phaseSet && !removalSet {
			return next.Mutate(ctx, m)
		}
		ids, err := m.IDs(ctx)
		if err != nil {
			return nil, err
		}
		if len(ids) == 0 {
			return next.Mutate(ctx, m)
		}
		rows, err := m.Client().Download.Query().Where(download.IDIn(ids...)).
			Select(download.FieldID, download.FieldPhase, download.FieldCleanupPendingSince).All(ctx)
		if err != nil {
			return nil, err
		}
		var phaseChanged, cleanupStarted bool
		for _, row := range rows {
			if phaseSet && row.Phase != to {
				if !DownloadPhaseAllowed(row.Phase, to) {
					return nil, fmt.Errorf("%w: download %s %s → %s", ErrDownloadTransition, row.ID, row.Phase, to)
				}
				phaseChanged = true
			}
			if removalSet && row.CleanupPendingSince == nil {
				cleanupStarted = true
			}
		}
		// A bulk builder uses one timestamp. Keep mixed bulk writes legal;
		// a row already in the phase or already pending may alert later.
		if phaseChanged {
			m.SetPhaseEnteredAt(now)
		}
		if cleanupStarted {
			m.SetCleanupPendingSince(now)
		}
		return next.Mutate(ctx, m)
	})
}
