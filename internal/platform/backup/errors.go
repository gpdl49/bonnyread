package backup

import "errors"

var (
	ErrCorruptArchive  = errors.New("backup archive is corrupt or truncated")
	ErrDialectMismatch = errors.New("backup dialect does not match")
	ErrExists          = errors.New("backup archive already exists")
	ErrIntegrity       = errors.New("sqlite integrity_check failed")
	ErrSchemaTooNew    = errors.New("backup schema version is newer than this binary")
	// ErrLogicalUpgradeDialect means a logical export from an older catalog
	// schema targets a database other than SQLite, where it cannot be upgraded.
	ErrLogicalUpgradeDialect = errors.New("logical import from an older schema version requires a SQLite target")
)
