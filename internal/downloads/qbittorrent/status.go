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
}

type Status string

const (
	Pending  Status = "pending"
	Checking Status = "checking"
	Complete Status = "complete"
	Failed   Status = "failed"
)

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

func (c *Client) List(ctx context.Context, category, hash string) ([]Torrent, error) {
	query := url.Values{"category": {category}}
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
