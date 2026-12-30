package roots

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type ScanSettings struct {
	FullIntervalSeconds  int
	LightIntervalSeconds int
	Watch                bool
}

type ScanSettingsInput struct {
	FullIntervalSeconds  *int
	LightIntervalSeconds *int
	Watch                *bool
}

// Per-root scan settings bounds (IMP-081). The scheduler ticks every
// scanScheduleInterval, so shorter intervals would not be honoured.
const (
	minFullScanSeconds  = 60 * 60
	minLightScanSeconds = 5 * 60
	maxScanSeconds      = 30 * 24 * 60 * 60
)

// rootScanSettings reads a root's scan settings. A root that was never
// scanned has the schema defaults.
func rootScanSettings(ctx context.Context, catalog *ent.Client, rootID string) (ScanSettings, error) {
	row, err := catalog.LibraryScan.Get(ctx, rootID)
	if ent.IsNotFound(err) {
		return ScanSettings{Watch: true, FullIntervalSeconds: 12 * 60 * 60, LightIntervalSeconds: 60 * 60}, nil
	}
	if err != nil {
		return ScanSettings{}, err
	}
	return ScanSettings{Watch: row.Watch, FullIntervalSeconds: int(row.IntervalS), LightIntervalSeconds: int(row.LightIntervalS)}, nil
}

// withScanSettings adds the scan settings to root folder resources.
func withScanSettings(ctx context.Context, catalog *ent.Client, roots ...*View) error {
	for _, root := range roots {
		settings, err := rootScanSettings(ctx, catalog, root.ID)
		if err != nil {
			return err
		}
		root.Scan = settings
	}
	return nil
}

// applyRootScanSettings stores the requested scan settings of a root in
// its LibraryScan row. It reports whether anything changed.
func applyRootScanSettings(ctx context.Context, tx *store.Tx, rootID string, input *ScanSettingsInput) (bool, error) {
	if input == nil {
		return false, nil
	}
	current, err := rootScanSettings(ctx, tx.Catalog, rootID)
	if err != nil {
		return false, err
	}
	next := current
	if input.Watch != nil {
		next.Watch = *input.Watch
	}
	if input.FullIntervalSeconds != nil {
		next.FullIntervalSeconds = *input.FullIntervalSeconds
	}
	if input.LightIntervalSeconds != nil {
		next.LightIntervalSeconds = *input.LightIntervalSeconds
	}
	switch {
	case next.FullIntervalSeconds < minFullScanSeconds || next.FullIntervalSeconds > maxScanSeconds:
		return false, problem(422, "validation_failed", "The full scan interval must be between 1 hour and 30 days.")
	case next.LightIntervalSeconds < minLightScanSeconds || next.LightIntervalSeconds > maxScanSeconds:
		return false, problem(422, "validation_failed", "The light scan interval must be between 5 minutes and 30 days.")
	case next.LightIntervalSeconds > next.FullIntervalSeconds:
		return false, problem(422, "validation_failed", "The light scan interval must not exceed the full scan interval.")
	}
	if next == current {
		return false, nil
	}
	row, err := ScanRow(ctx, tx, rootID)
	if err != nil {
		return false, err
	}
	return true, row.Update().SetWatch(next.Watch).SetIntervalS(int64(next.FullIntervalSeconds)).
		SetLightIntervalS(int64(next.LightIntervalSeconds)).AddVersion(1).Exec(ctx)
}

func ScanRow(ctx context.Context, tx *store.Tx, rootID string) (*ent.LibraryScan, error) {
	row, err := tx.Catalog.LibraryScan.Get(ctx, rootID)
	if ent.IsNotFound(err) {
		return tx.Catalog.LibraryScan.Create().SetID(rootID).Save(ctx)
	}
	return row, err
}
