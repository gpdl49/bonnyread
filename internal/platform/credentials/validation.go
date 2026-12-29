package credentials

import (
	"context"
	"fmt"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/credential"
)

// Validation is the stored verdict of the most recent credential test
// (MET-091, design/metadata-and-subtitles.md §A10).
type Validation string

const (
	ValidationUnknown Validation = "unknown"
	ValidationValid   Validation = "valid"
	ValidationInvalid Validation = "invalid"
)

// RecordValidation stores a test verdict and its time on the API key row
// that was tested. client may be a transaction's client.
//
// A user-origin verdict applies only while the stored key is still the one
// tested (key is compared, never logged); if an Admin replaced or removed
// it meanwhile, nothing is recorded and RecordValidation reports false.
// Project keys are compiled in and never stored, so their verdict is kept
// on a status-only row with an empty secret.
func RecordValidation(ctx context.Context, client *ent.Client, source projectkeys.Source, origin Origin, key string, verdict Validation, at time.Time) (bool, error) {
	if !projectkeys.Known(source) {
		return false, ErrUnknownSource
	}
	switch verdict {
	case ValidationValid, ValidationInvalid:
	default:
		return false, fmt.Errorf("credentials: cannot record verdict %q", verdict)
	}
	at = at.UTC()
	switch origin {
	case OriginUser:
		count, err := client.Credential.Update().Where(credential.SourceEQ(string(source)),
			credential.OriginEQ(credential.OriginUser), credential.KindEQ(credential.KindAPIKey), credential.SecretEQ(key)).
			SetStatus(credential.Status(verdict)).SetLastValidatedAt(at).Save(ctx)
		if err != nil {
			return false, databaseError(ctx, "record %s validation", source)
		}
		return count > 0, nil
	case OriginProject:
		_, err := client.ExecContext(ctx, `INSERT INTO credentials (source, origin, kind, secret, expires_at, status, last_validated_at)
			VALUES ($1, 'project', 'api_key', '', NULL, $2, $3)
			ON CONFLICT (source, origin, kind) DO UPDATE SET status = excluded.status,
				last_validated_at = excluded.last_validated_at`,
			string(source), string(verdict), at)
		if err != nil {
			return false, databaseError(ctx, "record %s validation", source)
		}
		return true, nil
	default:
		return false, ErrNoCredential
	}
}

// ValidationOf returns the stored verdict for source's API key of the given
// origin, and when it was reached (nil if never).
func ValidationOf(ctx context.Context, client *ent.Client, source projectkeys.Source, origin Origin) (Validation, *time.Time, error) {
	if origin == OriginNone {
		return ValidationUnknown, nil, nil
	}
	row, err := client.Credential.Query().Where(credential.SourceEQ(string(source)),
		credential.OriginEQ(credential.Origin(origin)), credential.KindEQ(credential.KindAPIKey)).
		Select(credential.FieldStatus, credential.FieldLastValidatedAt).Only(ctx)
	if ent.IsNotFound(err) {
		return ValidationUnknown, nil, nil
	}
	if err != nil {
		return "", nil, fmt.Errorf("read %s validation: %w", source, err)
	}
	var at *time.Time
	if row.LastValidatedAt != nil {
		utc := row.LastValidatedAt.UTC()
		at = &utc
	}
	return Validation(row.Status), at, nil
}

func databaseError(ctx context.Context, format string, args ...any) error {
	message := fmt.Sprintf(format, args...)
	// Driver errors can quote statement parameters; keep only the context
	// error, if any.
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("%s: %w", message, err)
	}
	return fmt.Errorf("%s: database error", message)
}
