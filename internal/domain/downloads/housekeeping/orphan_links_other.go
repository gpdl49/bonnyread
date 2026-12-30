//go:build !unix

package housekeeping

import "time"

// Unknown link counts keep identified payloads on this platform.
func orphanMetadata(string) (uint64, uint64, time.Time, error) { return 0, 0, time.Time{}, nil }
