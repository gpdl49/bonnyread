// Package drivers lists the native tracker drivers (ACQ-013, ACQ-016).
package drivers

import (
	"slices"

	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native/animebytes"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native/avistaz"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native/beyondhd"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native/btn"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native/filelist"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native/hdbits"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/native/ptp"
)

var all = []*native.Driver{&btn.Driver, &ptp.Driver, &hdbits.Driver, &beyondhd.Driver, &animebytes.Driver, &filelist.Driver,
	&avistaz.AvistaZ, &avistaz.CinemaZ, &avistaz.PrivateHD, &avistaz.AnimeZ}

// All returns the native drivers sorted by id.
func All() []*native.Driver {
	result := slices.Clone(all)
	slices.SortFunc(result, func(a, b *native.Driver) int {
		switch {
		case a.ID < b.ID:
			return -1
		case a.ID > b.ID:
			return 1
		}
		return 0
	})
	return result
}

// Lookup returns the driver with id.
func Lookup(id string) (*native.Driver, bool) {
	for _, d := range all {
		if d.ID == id {
			return d, true
		}
	}
	return nil, false
}

// Superseding returns the native driver that supersedes a Cardigann
// definition id (ACQ-015, ACQ-054).
func Superseding(definitionID string) (*native.Driver, bool) {
	for _, d := range all {
		if slices.Contains(d.Supersedes, definitionID) {
			return d, true
		}
	}
	return nil, false
}
