package backup

import "errors"

var (
	ErrCorruptArchive  = errors.New("backup archive is corrupt or truncated")
	ErrDialectMismatch = errors.New("backup dialect does not match")
	ErrExists          = errors.New("backup archive already exists")
	ErrIntegrity       = errors.New("sqlite integrity_check failed")
	ErrSchemaTooNew    = errors.New("backup schema version is newer than this binary")
)
