package placement

import (
	"context"
	"log/slog"
	"os"
	"sync"
	"time"
)

var warnUnlockedMutation sync.Once

// HoldMutationLock serialises work on filesystems that support shared
// file locks. The journal and no-replace operations also guard the work
// on a filesystem that cannot provide the lock.
func HoldMutationLock(ctx context.Context, root *os.Root) (func(), error) {
	file, err := openRegular(root, RootMarker)
	if err != nil {
		return nil, err
	}
	for {
		acquired, supported, err := tryMutationLock(file)
		switch {
		case err != nil:
			file.Close()
			return nil, err
		case acquired:
			return func() { _ = file.Close() }, nil
		case !supported:
			file.Close()
			warnUnlockedMutation.Do(func() {
				slog.WarnContext(ctx, "Library filesystem does not support an import lock")
			})
			return func() {}, nil
		}
		timer := time.NewTimer(100 * time.Millisecond)
		select {
		case <-ctx.Done():
			timer.Stop()
			file.Close()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}
