package requestadapter

import (
	"context"
	"errors"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
)

// RecordDenied audits a request permission denial and returns err
// unchanged, keeping its code. Call it after the transaction has rolled back:
// the audit entry needs its own.
func RecordDenied(ctx context.Context, audit func(context.Context, string, string) error, operation string, err error) error {
	var denied *httpapi.PermissionDenied
	if !errors.As(err, &denied) {
		return err
	}
	if err := audit(ctx, operation, denied.Permission); err != nil {
		return err
	}
	return err
}
