package qbittorrent

import (
	"context"
	"encoding/json"
	"net/http"
)

// TorrentDisconnected reports the daemon's outbound status. A firewalled
// client can still connect to trackers and peers and is not disconnected.
// See the qBittorrent WebUI API's GET /api/v2/transfer/info.
func (c *Client) TorrentDisconnected(ctx context.Context) (bool, error) {
	data, err := c.call(ctx, http.MethodGet, "transfer/info", nil, nil, "")
	if err != nil {
		return false, err
	}
	var reply struct {
		Status string `json:"connection_status"`
	}
	if err := json.Unmarshal(data, &reply); err != nil {
		return false, ErrResponse
	}
	return reply.Status == "disconnected", nil
}
