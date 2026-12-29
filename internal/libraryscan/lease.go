package libraryscan

import (
	"context"
	"database/sql"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/lease"
)

// The watcher is a client of the platform lease API (PLT-055–061).
type (
	Lease  = lease.Lease
	Leases = lease.Manager
)

// ErrLeaseLost is returned by Fence when the holder no longer owns the
// lease token (PLT-058).
var ErrLeaseLost = lease.ErrLost

// Lease defaults (PLT-059).
const (
	DefaultLeaseTTL    = lease.DefaultTTL
	DefaultLeaseFollow = lease.DefaultFollow
)

// LeasePool is the pool prefix that balances watcher leases (PLT-060).
const LeasePool = "watch:"

// Fence fails a transaction whose write was caused by leased work when the
// lease's token changed (PLT-058).
func Fence(ctx context.Context, tx *sql.Tx, held Lease, postgres bool) error {
	return lease.Fence(ctx, tx, held, postgres)
}

func sleep(ctx context.Context, d time.Duration) { lease.Sleep(ctx, d) }
