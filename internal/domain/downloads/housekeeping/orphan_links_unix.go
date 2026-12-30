//go:build unix

package housekeeping

import (
	"time"

	"golang.org/x/sys/unix"
)

func orphanMetadata(path string) (device, links uint64, changed time.Time, err error) {
	var stat unix.Stat_t
	if err := unix.Lstat(path, &stat); err != nil {
		return 0, 0, time.Time{}, err
	}
	return uint64(stat.Dev), uint64(stat.Nlink), time.Unix(stat.Ctim.Unix()), nil
}
