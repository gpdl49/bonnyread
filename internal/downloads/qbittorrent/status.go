package qbittorrent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
)

type Torrent struct {
	Hash        string   `json:"hash"`
	Category    string   `json:"category"`
	SavePath    string   `json:"save_path"`
	ContentPath string   `json:"content_path"`
	State       string   `json:"state"`
	Progress    *float64 `json:"progress"`
	Remaining   *int64   `json:"amount_left"`
	// Seeding and swarm state. Private is reported by qBittorrent 5.0 and
	// later; older versions leave it nil.
	Private     *bool   `json:"private,omitempty"`
	Ratio       float64 `json:"ratio"`
	SeedingTime int64   `json:"seeding_time"`
	Downloaded  int64   `json:"downloaded"`
	Size        int64   `json:"size"`
	Seeds       int64   `json:"num_seeds"`
	Leechers    int64   `json:"num_leechs"`
	// Transfer rates in bytes per second and the ETA in seconds. ETA is
	// InfiniteETA when the client cannot estimate one, and zero when it
	// reports none.
	DownRate int64 `json:"dlspeed"`
	UpRate   int64 `json:"upspeed"`
	ETA      int64 `json:"eta"`
	// LastActivity is the Unix time of the last transfer, or zero.
	LastActivity int64 `json:"last_activity"`
	// Tracker is the classified tracker status (tracker.Status); the
	// transport fills it, never the client's JSON. Empty means unknown.
	Tracker string `json:"-"`
}

// InfiniteETA is the ETA qBittorrent reports when it cannot estimate one
// (100 days, in seconds). Translators report it for the same case, so that
// a stalled download always exceeds a max-ETA policy.
const InfiniteETA int64 = 8640000

type Status string

const (
	Pending  Status = "pending"
	Checking Status = "checking"
	Complete Status = "complete"
	Failed   Status = "failed"
)

// Active reports whether a downloading torrent is trying to transfer, so
// that its no-progress clock runs (DLD-051). Paused, queued and checking
// torrents freeze the clock.
func (t Torrent) Active() bool {
	switch t.State {
	case "downloading", "stalledDL", "metaDL", "forcedDL", "forcedMetaDL":
		return true
	}
	return false
}

// Problem classifies a client error state at the adapter boundary (DLD-004).
func (t Torrent) Problem() string {
	switch t.State {
	case "error":
		return "torrent_error"
	case "missingFiles":
		return "missing_files"
	}
	return ""
}

func (t Torrent) Status() Status {
	switch t.State {
	case "checkingUP", "checkingDL", "checkingResumeData", "moving", "allocating":
		return Checking
	case "error", "missingFiles":
		return Failed
	case "uploading", "stalledUP", "queuedUP", "forcedUP", "pausedUP", "stoppedUP":
		if t.Progress != nil && *t.Progress == 1 && t.Remaining != nil && *t.Remaining == 0 && t.ContentPath != "" {
			return Complete
		}
	}
	return Pending
}

// List returns the torrents of category, or every torrent when it is empty.
func (c *Client) List(ctx context.Context, category, hash string) ([]Torrent, error) {
	query := url.Values{}
	// qBittorrent reads a present but empty category as "uncategorised".
	if category != "" {
		query.Set("category", category)
	}
	if hash != "" {
		if !hashPattern.MatchString(hash) {
			return nil, ErrConfig
		}
		query.Set("hashes", hash)
	}
	data, err := c.call(ctx, http.MethodGet, "torrents/info", query, nil, "")
	if err != nil {
		return nil, err
	}
	var torrents []Torrent
	if json.Unmarshal(data, &torrents) != nil || torrents == nil {
		return nil, ErrResponse
	}
	for _, torrent := range torrents {
		if !hashPattern.MatchString(torrent.Hash) {
			return nil, ErrResponse
		}
	}
	if hash != "" {
		// A single-torrent listing feeds the per-download observation, so
		// it carries the tracker status (DLD-021). Category-wide polls skip
		// the per-torrent request. A failed tracker read leaves it unknown.
		for i := range torrents {
			if status, err := c.Trackers(ctx, torrents[i].Hash); err == nil {
				torrents[i].Tracker = string(status)
			}
		}
	}
	return torrents, nil
}

type Space struct {
	DefaultSavePath string `json:"save_path"`
	Available       *int64 `json:"-"`
}

func (c *Client) FreeSpace(ctx context.Context) (Space, error) {
	data, err := c.call(ctx, http.MethodGet, "app/preferences", nil, nil, "")
	if err != nil {
		return Space{}, err
	}
	var space Space
	if json.Unmarshal(data, &space) != nil || space.DefaultSavePath == "" {
		return Space{}, ErrResponse
	}
	data, err = c.call(ctx, http.MethodGet, "sync/maindata", url.Values{"rid": {"0"}}, nil, "")
	if err != nil {
		return Space{}, err
	}
	var sync struct {
		ServerState struct {
			Free *int64 `json:"free_space_on_disk"`
		} `json:"server_state"`
	}
	if json.Unmarshal(data, &sync) != nil {
		return Space{}, ErrResponse
	}
	if sync.ServerState.Free != nil && *sync.ServerState.Free >= 0 {
		space.Available = sync.ServerState.Free
	}
	return space, nil
}
