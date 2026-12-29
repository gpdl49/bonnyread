package backup

import (
	"fmt"

	"github.com/gpdl49/bonnyread/internal/platform/storage"
)

const stagingPrefix = ".bonnyread-archive-"

// publishAtomic makes a closed, synced staging file visible as destination in
// the same directory and makes the new entry durable (storage.Publish). An
// existing destination is never replaced.
func publishAtomic(stagingPath, destination string) error {
	if err := storage.Publish(stagingPath, destination); err != nil {
		return fmt.Errorf("publish backup archive: %w", err)
	}
	return nil
}
