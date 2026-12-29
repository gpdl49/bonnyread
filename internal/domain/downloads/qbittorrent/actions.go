package qbittorrent

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/tracker"
)

// Optional WebAPI operations behind the DLD-017 capabilities: tracker
// status, stop/start, cosmetic tags and file selection.

// Tracker status codes of torrents/trackers.
const (
	trackerDisabled     = 0
	trackerNotContacted = 1
	trackerWorking      = 2
	trackerUpdating     = 3
	trackerNotWorking   = 4
)

type trackerEntry struct {
	URL     string `json:"url"`
	Status  int    `json:"status"`
	Message string `json:"msg"`
}

// Trackers classifies one torrent's trackers (DLD-005). The DHT, PeX and
// LSD pseudo-trackers ("** [DHT] **") say nothing about registration.
func (c *Client) Trackers(ctx context.Context, hash string) (tracker.Status, error) {
	if !hashPattern.MatchString(hash) {
		return tracker.Unknown, ErrConfig
	}
	data, err := c.call(ctx, http.MethodGet, "torrents/trackers", url.Values{"hash": {hash}}, nil, "")
	if err != nil {
		return tracker.Unknown, err
	}
	var entries []trackerEntry
	if json.Unmarshal(data, &entries) != nil {
		return tracker.Unknown, ErrResponse
	}
	return classifyTrackers(entries), nil
}

func classifyTrackers(entries []trackerEntry) tracker.Status {
	announces := make([]tracker.Announce, 0, len(entries))
	for _, entry := range entries {
		if strings.HasPrefix(entry.URL, "** [") {
			continue
		}
		switch entry.Status {
		case trackerWorking:
			announces = append(announces, tracker.Announce{Contacted: true, Working: true})
		case trackerNotWorking:
			announces = append(announces, tracker.Announce{Contacted: true, Message: entry.Message})
		case trackerUpdating:
			// An announce in flight keeps the last message; only a
			// failure text counts.
			if entry.Message != "" {
				announces = append(announces, tracker.Announce{Contacted: true, Message: entry.Message})
			}
		case trackerDisabled, trackerNotContacted:
		}
	}
	return tracker.Summarise(announces)
}

func (c *Client) post(ctx context.Context, endpoint string, form url.Values) error {
	_, err := c.call(ctx, http.MethodPost, endpoint, nil, []byte(form.Encode()), "application/x-www-form-urlencoded")
	return err
}

// Stop stops one torrent. qBittorrent 5 renamed pause to stop; a 404 from
// torrents/stop falls back to the 4.x endpoint.
func (c *Client) Stop(ctx context.Context, hash string) error {
	return c.either(ctx, "torrents/stop", "torrents/pause", hash)
}

// Start starts one torrent (torrents/start, or torrents/resume on 4.x).
func (c *Client) Start(ctx context.Context, hash string) error {
	return c.either(ctx, "torrents/start", "torrents/resume", hash)
}

// Reannounce announces one torrent to its trackers now
// (torrents/reannounce).
func (c *Client) Reannounce(ctx context.Context, hash string) error {
	if !hashPattern.MatchString(hash) {
		return ErrConfig
	}
	return c.post(ctx, "torrents/reannounce", url.Values{"hashes": {hash}})
}

func (c *Client) either(ctx context.Context, current, legacy, hash string) error {
	if !hashPattern.MatchString(hash) {
		return ErrConfig
	}
	form := url.Values{"hashes": {hash}}
	err := c.post(ctx, current, form)
	if errors.Is(err, ErrRejected) {
		err = c.post(ctx, legacy, form)
	}
	return err
}

func validTags(tags []string) bool {
	for _, tag := range tags {
		if tag == "" || strings.TrimSpace(tag) != tag || strings.ContainsAny(tag, ",\x00\r\n") {
			return false
		}
	}
	return len(tags) > 0
}

// AddTags adds cosmetic tags to one torrent; its category is untouched
// (DLD-022). qBittorrent creates unknown tags.
func (c *Client) AddTags(ctx context.Context, hash string, tags []string) error {
	if !hashPattern.MatchString(hash) || !validTags(tags) {
		return ErrConfig
	}
	return c.post(ctx, "torrents/addTags", url.Values{"hashes": {hash}, "tags": {strings.Join(tags, ",")}})
}

// RemoveTags removes cosmetic tags from one torrent.
func (c *Client) RemoveTags(ctx context.Context, hash string, tags []string) error {
	if !hashPattern.MatchString(hash) || !validTags(tags) {
		return ErrConfig
	}
	return c.post(ctx, "torrents/removeTags", url.Values{"hashes": {hash}, "tags": {strings.Join(tags, ",")}})
}

// File is one file of a torrent. Priority 0 means skipped.
type File struct {
	Index    int    `json:"index"`
	Name     string `json:"name"`
	Size     int64  `json:"size"`
	Priority int    `json:"priority"`
}

// Files lists one torrent's files. A magnet still fetching metadata has
// none. Versions before 2.8.2 omit index; the position is the index.
func (c *Client) Files(ctx context.Context, hash string) ([]File, error) {
	if !hashPattern.MatchString(hash) {
		return nil, ErrConfig
	}
	data, err := c.call(ctx, http.MethodGet, "torrents/files", url.Values{"hash": {hash}}, nil, "")
	if err != nil {
		return nil, err
	}
	var raw []map[string]json.RawMessage
	if json.Unmarshal(data, &raw) != nil || raw == nil {
		return nil, ErrResponse
	}
	var files []File
	if json.Unmarshal(data, &files) != nil {
		return nil, ErrResponse
	}
	for i := range files {
		if _, indexed := raw[i]["index"]; !indexed {
			files[i].Index = i
		}
		if files[i].Name == "" || files[i].Size < 0 || files[i].Index < 0 {
			return nil, ErrResponse
		}
	}
	return files, nil
}

// SkipFiles sets priority 0 ("do not download") on the given file indexes.
func (c *Client) SkipFiles(ctx context.Context, hash string, indexes []int) error {
	if !hashPattern.MatchString(hash) {
		return ErrConfig
	}
	if len(indexes) == 0 {
		return nil
	}
	ids := make([]string, 0, len(indexes))
	for _, index := range indexes {
		if index < 0 {
			return ErrConfig
		}
		ids = append(ids, strconv.Itoa(index))
	}
	return c.post(ctx, "torrents/filePrio", url.Values{"hash": {hash}, "id": {strings.Join(ids, "|")}, "priority": {"0"}})
}
