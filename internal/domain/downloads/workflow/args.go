package workflow

import "github.com/riverqueue/river/rivertype"

type Args struct {
	Action string `json:"action"`
	// ItemID is the movie item (RDM-005); zero for TV actions.
	ItemID    int64  `json:"itemId"`
	Target    string `json:"target"`
	Owner     string `json:"owner"`
	Requester string `json:"requester,omitempty"`
	Automatic bool   `json:"automatic,omitempty"`
	// Backlog marks an automatic search from the backlog lane, which spends
	// the backlog budget class.
	Backlog           bool                  `json:"backlog,omitempty"`
	AfterJobID        int64                 `json:"afterJobId,omitempty"`
	UsenetTarget      string                `json:"usenetTarget,omitempty"`
	TorrentTarget     string                `json:"torrentTarget,omitempty"`
	TVRequestScope    *TVRequestSearchScope `json:"tvRequestScope,omitempty"`
	TVSeasonPlacement string                `json:"tvSeasonPlacement,omitempty"`
	TVSeasonRoot      string                `json:"tvSeasonRoot,omitempty"`
	// RootID is the root folder of a recorded import whose source a Clean
	// job releases.
	RootID string `json:"rootId,omitempty"`
}

func (Args) Kind() string { return "first_live" }

// The TVSearch row pins the episode and slot. Keep the approved placement and
// numbering in the job so a later catalog or root change cannot retarget it.
type TVRequestSearchScope struct {
	Root     string `json:"root"`
	SeriesID int64  `json:"seriesId,string"`
	SeasonID int64  `json:"seasonId,string"`
	Season   int    `json:"season"`
	Episode  int    `json:"episode"`
}

func JobState(state rivertype.JobState) string {
	switch state {
	case rivertype.JobStateRunning:
		return "running"
	case rivertype.JobStateCompleted:
		return "succeeded"
	case rivertype.JobStateDiscarded:
		return "failed"
	case rivertype.JobStateCancelled:
		return "cancelled"
	default:
		return "queued"
	}
}
