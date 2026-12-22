package transmission

import (
	"context"
	"encoding/json"
	"net/url"
	"path"
	"slices"
	"strings"
)

type AddRequest struct {
	URL      string // Magnet URI.
	File     []byte // Torrent metainfo.
	Category string // Applied as a Transmission label.
	SavePath string // Absolute path on the daemon.
	Paused   bool
}

type AddResult struct {
	Hash      string
	Duplicate bool
}

func (c *Client) Add(ctx context.Context, input AddRequest) (AddResult, error) {
	if (input.URL == "") == (len(input.File) == 0) || !validLabel(input.Category) ||
		!path.IsAbs(input.SavePath) || strings.ContainsAny(input.SavePath, "\x00\r\n") {
		return AddResult{}, ErrConfig
	}
	args := map[string]any{
		"download-dir": input.SavePath,
		"labels":       []string{input.Category},
		"paused":       input.Paused,
	}
	if input.URL == "" {
		args["metainfo"] = input.File // encoding/json encodes []byte as base64.
	} else {
		magnet, err := url.Parse(input.URL)
		if err != nil || magnet.Scheme != "magnet" || magnet.Host != "" || magnet.User != nil ||
			magnet.Opaque != "" || magnet.Path != "" || strings.Contains(input.URL, "#") || magnet.Query().Get("xt") == "" {
			return AddResult{}, ErrConfig
		}
		args["filename"] = input.URL
	}
	type torrentRef struct {
		Hash string `json:"hashString"`
	}
	var reply struct {
		Added     *torrentRef `json:"torrent-added"`
		Duplicate *torrentRef `json:"torrent-duplicate"`
	}
	if err := c.call(ctx, "torrent-add", args, &reply); err != nil {
		return AddResult{}, err
	}
	if (reply.Added == nil) == (reply.Duplicate == nil) {
		return AddResult{}, ErrResponse
	}
	ref := reply.Added
	if ref == nil {
		ref = reply.Duplicate
	}
	if !hashPattern.MatchString(ref.Hash) {
		return AddResult{}, ErrResponse
	}
	return AddResult{Hash: strings.ToLower(ref.Hash), Duplicate: reply.Duplicate != nil}, nil
}

type Activity int

const (
	Stopped Activity = iota
	CheckQueued
	Checking
	DownloadQueued
	Downloading
	SeedQueued
	Seeding
)

type TorrentError int

const (
	NoError TorrentError = iota
	TrackerWarning
	TrackerError
	LocalError
)

type Torrent struct {
	Hash             string        `json:"hashString"`
	Name             string        `json:"name"`
	Labels           []string      `json:"labels"`
	SavePath         string        `json:"downloadDir"`
	Activity         *Activity     `json:"status"`
	Error            TorrentError  `json:"error"`
	Progress         *float64      `json:"percentDone"`
	MetadataProgress *float64      `json:"metadataPercentComplete"`
	Remaining        *int64        `json:"leftUntilDone"`
	Downloaded       int64         `json:"downloadedEver"`
	Size             int64         `json:"totalSize"`
	Wanted           int64         `json:"sizeWhenDone"`
	DownRate         int64         `json:"rateDownload"`
	UpRate           int64         `json:"rateUpload"`
	ETA              int64         `json:"eta"`
	Ratio            float64       `json:"uploadRatio"`
	SeedingTime      int64         `json:"secondsSeeding"`
	LastActivity     int64         `json:"activityDate"`
	Private          *bool         `json:"isPrivate"`
	Trackers         []TrackerStat `json:"trackerStats"`
}

type TrackerStat struct {
	HasAnnounced          bool   `json:"hasAnnounced"`
	LastAnnounceSucceeded bool   `json:"lastAnnounceSucceeded"`
	LastAnnounceTimedOut  bool   `json:"lastAnnounceTimedOut"`
	LastAnnounceResult    string `json:"lastAnnounceResult"`
	Seeders               int64  `json:"seederCount"`
	Leechers              int64  `json:"leecherCount"`
}

// List returns observations for all torrents matching the optional label and
// hash. Transmission filters by hash on the server. Labels are filtered here.
func (c *Client) List(ctx context.Context, label, hash string) ([]Torrent, error) {
	args := map[string]any{"fields": []string{
		"hashString", "name", "labels", "downloadDir", "status", "error",
		"percentDone", "metadataPercentComplete", "leftUntilDone", "downloadedEver",
		"totalSize", "sizeWhenDone", "rateDownload", "rateUpload", "eta", "uploadRatio",
		"secondsSeeding", "activityDate", "isPrivate", "trackerStats",
	}}
	if hash != "" {
		if !hashPattern.MatchString(hash) {
			return nil, ErrConfig
		}
		args["ids"] = []string{strings.ToLower(hash)}
	}
	var reply struct {
		Torrents []Torrent `json:"torrents"`
	}
	if err := c.call(ctx, "torrent-get", args, &reply); err != nil {
		return nil, err
	}
	if reply.Torrents == nil {
		return nil, ErrResponse
	}
	items := reply.Torrents[:0]
	for _, torrent := range reply.Torrents {
		if !hashPattern.MatchString(torrent.Hash) || torrent.Activity == nil ||
			*torrent.Activity < Stopped || *torrent.Activity > Seeding ||
			(label != "" && torrent.Labels == nil) ||
			(hash != "" && !strings.EqualFold(hash, torrent.Hash)) {
			return nil, ErrResponse
		}
		if label == "" || slices.Contains(torrent.Labels, label) {
			torrent.Hash = strings.ToLower(torrent.Hash)
			items = append(items, torrent)
		}
	}
	return items, nil
}

type File struct {
	Index      int
	Name       string `json:"name"`
	Size       int64  `json:"length"`
	Downloaded int64  `json:"bytesCompleted"`
	Wanted     bool
}

func (c *Client) Files(ctx context.Context, hash string) ([]File, error) {
	var reply struct {
		Torrents []struct {
			Hash   string            `json:"hashString"`
			Files  []File            `json:"files"`
			Wanted []json.RawMessage `json:"wanted"`
		} `json:"torrents"`
	}
	args := map[string]any{"fields": []string{"hashString", "files", "wanted"}}
	if err := c.forTorrent(ctx, "torrent-get", hash, args, &reply); err != nil {
		return nil, err
	}
	if reply.Torrents != nil && len(reply.Torrents) == 0 {
		return nil, ErrNotFound
	}
	if len(reply.Torrents) != 1 || !strings.EqualFold(reply.Torrents[0].Hash, hash) {
		return nil, ErrResponse
	}
	torrent := reply.Torrents[0]
	if torrent.Files == nil || torrent.Wanted == nil || len(torrent.Files) != len(torrent.Wanted) {
		return nil, ErrResponse
	}
	for i := range torrent.Files {
		file := &torrent.Files[i]
		if file.Name == "" || file.Size < 0 || file.Downloaded < 0 || file.Downloaded > file.Size {
			return nil, ErrResponse
		}
		file.Index = i
		// Transmission 4.0.0 and 4.0.1 returned booleans. Later 4.0
		// patches restored 0 and 1 for compatibility with older clients.
		switch string(torrent.Wanted[i]) {
		case "true", "1":
			file.Wanted = true
		case "false", "0":
		default:
			return nil, ErrResponse
		}
	}
	return torrent.Files, nil
}

func (c *Client) Skip(ctx context.Context, hash string, indexes []int) error {
	if !hashPattern.MatchString(hash) {
		return ErrConfig
	}
	for _, index := range indexes {
		if index < 0 {
			return ErrConfig
		}
	}
	// Transmission interprets an empty array as all files.
	if len(indexes) == 0 {
		return nil
	}
	return c.forTorrent(ctx, "torrent-set", hash, map[string]any{"files-unwanted": indexes}, nil)
}

// SetLabels replaces the torrent's labels. An empty slice clears them.
func (c *Client) SetLabels(ctx context.Context, hash string, labels []string) error {
	for _, label := range labels {
		if !validLabel(label) {
			return ErrConfig
		}
	}
	if labels == nil {
		labels = []string{}
	}
	return c.forTorrent(ctx, "torrent-set", hash, map[string]any{"labels": labels}, nil)
}

func validLabel(label string) bool {
	return strings.TrimSpace(label) == label && label != "" && !strings.ContainsAny(label, ",\x00\r\n")
}

// Remove is idempotent for an absent hash. Set deleteData to remove the payload too.
func (c *Client) Remove(ctx context.Context, hash string, deleteData bool) error {
	return c.forTorrent(ctx, "torrent-remove", hash, map[string]any{"delete-local-data": deleteData}, nil)
}

func (c *Client) Start(ctx context.Context, hash string) error {
	return c.forTorrent(ctx, "torrent-start", hash, nil, nil)
}

func (c *Client) Stop(ctx context.Context, hash string) error {
	return c.forTorrent(ctx, "torrent-stop", hash, nil, nil)
}

func (c *Client) Reannounce(ctx context.Context, hash string) error {
	return c.forTorrent(ctx, "torrent-reannounce", hash, nil, nil)
}

// forTorrent requires a hash because omitted or empty ids can address every torrent.
func (c *Client) forTorrent(ctx context.Context, method, hash string, args map[string]any, output any) error {
	if !hashPattern.MatchString(hash) {
		return ErrConfig
	}
	if args == nil {
		args = make(map[string]any, 1)
	}
	args["ids"] = []string{strings.ToLower(hash)}
	return c.call(ctx, method, args, output)
}
