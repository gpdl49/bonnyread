package service

import (
	"errors"
	"os"

	"github.com/gpdl49/bonnyread/internal/platform/backup"
)

type ArchiveFailure struct{ Code, Detail string }

func ArchiveFailureOf(err error) (ArchiveFailure, bool) {
	switch {
	case errors.Is(err, os.ErrNotExist):
		return ArchiveFailure{Code: "not_found", Detail: "Backup archive not found."}, true
	case errors.Is(err, backup.ErrEncryptedArchive):
		return ArchiveFailure{Code: "validation_failed", Detail: "The archive requires a valid passphrase."}, true
	case errors.Is(err, backup.ErrSanitisedConfirmation):
		return ArchiveFailure{Code: "validation_failed", Detail: "Confirm that credentials must be re-entered after import."}, true
	case errors.Is(err, backup.ErrRestorePending):
		return ArchiveFailure{Code: "conflict", Detail: "A database restore or import is already staged. Restart Bonnyread to apply it."}, true
	case errors.Is(err, backup.ErrSchemaTooNew):
		return ArchiveFailure{Code: "schema_too_new", Detail: "The archive was created by a newer Bonnyread schema. Upgrade Bonnyread before importing it."}, true
	case errors.Is(err, backup.ErrSchemaUnknown):
		return ArchiveFailure{Code: "schema_unknown", Detail: "The archive's schema version is not one this build recognises."}, true
	case errors.Is(err, backup.ErrLogicalUpgradeDialect), errors.Is(err, backup.ErrDialectMismatch), errors.Is(err, backup.ErrUnsupportedManifest), errors.Is(err, backup.ErrCorruptArchive),
		errors.Is(err, backup.ErrIntegrity), errors.Is(err, backup.ErrUnsafeMember), errors.Is(err, backup.ErrArchiveLimit):
		return ArchiveFailure{Code: "validation_failed", Detail: "The archive is invalid or incompatible with this build."}, true
	default:
		return ArchiveFailure{}, false
	}
}
