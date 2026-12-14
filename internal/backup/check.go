package backup

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
)

// ErrQuickCheck means PRAGMA quick_check reported corruption.
var ErrQuickCheck = errors.New("sqlite quick_check failed")

// QuickCheck runs PRAGMA quick_check on db before a pre-migration snapshot (PLT-012 / DEP-093).
func QuickCheck(ctx context.Context, db *sql.DB) error {
	if db == nil {
		return errors.New("database is required")
	}
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("%w: %s", ErrQuickCheck, result)
	}
	return nil
}
