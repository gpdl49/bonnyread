package downloads

import (
	"time"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/platform/store/model"
)

func KnownPublic(private *bool) bool { return private != nil && !*private }

// mergePrivate applies DLD-012: once private, never public again.
func MergePrivate(current, reported *bool) *bool {
	switch {
	case current != nil && *current:
		return current
	case reported != nil:
		value := *reported
		return &value
	default:
		return current
	}
}

func ObservationOf(t dlclient.Observation) *model.TorrentObservation {
	observed := &model.TorrentObservation{State: t.ClientState, Ratio: t.Ratio, SeedingSeconds: int64(t.SeedingTime / time.Second),
		Seeds: t.Seeders, Peers: t.Leechers, Downloaded: t.Downloaded, Size: t.Total,
		DownRate: t.DownRate, UpRate: t.UpRate, ETASeconds: int64(t.ETA / time.Second)}
	if t.Tracker != dlclient.TrackerUnknown {
		observed.Tracker = string(t.Tracker)
	}
	if t.Progress != nil {
		observed.Progress = *t.Progress
	}
	return observed
}
