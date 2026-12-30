package evaluation

import (
	"context"
	"database/sql"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

// ReadSnapshot keeps policy rows, conditions, delay settings and generation
// on the same database snapshot. A caller doing commit-time revalidation
// already has a writer transaction and reads directly from its client.
func ReadSnapshot[T any](ctx context.Context, catalog *ent.Client, read func(*ent.Client) (T, error)) (T, error) {
	var zero T
	tx, err := catalog.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelSerializable})
	if err != nil {
		return zero, err
	}
	defer tx.Rollback()
	value, err := read(tx.Client())
	if err != nil {
		return zero, err
	}
	return value, tx.Commit()
}

// ProfileGeneration is the sequence of the last committed policy change.
func ProfileGeneration(ctx context.Context, catalog *ent.Client) (int64, error) {
	row, err := catalog.ProfileGeneration.Get(ctx, 1)
	if ent.IsNotFound(err) {
		return Generation(ctx, catalog, "profiles")
	}
	if err != nil {
		return 0, err
	}
	return row.Generation, nil
}

// PublishProfileChange advances the durable generation and publishes its
// scope in the same transaction as the effective policy.
func PublishProfileChange(ctx context.Context, tx *store.Tx, data map[string]any) error {
	row, err := tx.Catalog.ProfileGeneration.UpdateOneID(1).AddGeneration(1).Save(ctx)
	if ent.IsNotFound(err) {
		previous, readErr := Generation(ctx, tx.Catalog, "profiles")
		if readErr != nil {
			return readErr
		}
		row, err = tx.Catalog.ProfileGeneration.Create().SetID(1).SetGeneration(previous + 1).Save(ctx)
	}
	if err != nil {
		return err
	}
	data["generation"] = row.Generation
	return tx.Publish(ctx, "profiles", "profiles.changed", data)
}
