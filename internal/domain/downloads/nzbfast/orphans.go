package nzbfast

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
)

// OrphanQueue supplies the unfiltered queue count for DLD-020. A qualified
// transport is required even when this run has only torrent candidates.
func (client *Client) OrphanQueue(ctx context.Context) (int, int64, error) {
	var version struct {
		NZBFast string `json:"nzbfast"`
	}
	if err := client.request(ctx, http.MethodGet, url.Values{"mode": {"version"}}, "", nil, &version); err != nil {
		return 0, 0, err
	}
	if !slices.Contains(qualifiedVersions, version.NZBFast) {
		return 0, 0, errors.New("NZBFast version is not qualified for orphan cleanup")
	}
	uptime, err := client.orphanUptime(ctx)
	if err != nil {
		return 0, 0, err
	}
	rows, err := client.queue(ctx)
	return len(rows), uptime, err
}

func (client *Client) orphanUptime(ctx context.Context) (int64, error) {
	var status struct {
		Uptime *int64 `json:"UpTimeSec"`
	}
	if err := client.orphanRPC(ctx, "status", "[]", &status); err != nil {
		return 0, err
	}
	if status.Uptime == nil || *status.Uptime < 0 {
		return 0, errors.New("NZBFast did not supply its uptime")
	}
	return *status.Uptime, nil
}

func (client *Client) orphanRPC(ctx context.Context, method, params string, result any) error {
	endpoint := *client.rpcEndpoint
	body := fmt.Sprintf(`{"jsonrpc":"2.0","method":%q,"params":%s,"id":1}`, method, params)
	var reply struct {
		ID     int             `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if err := client.requestEndpoint(ctx, http.MethodPost, endpoint, "application/json", strings.NewReader(body), &reply, false, true); err != nil {
		return err
	}
	if reply.ID != 1 || len(reply.Result) == 0 || string(reply.Result) == "null" ||
		(len(reply.Error) != 0 && string(reply.Error) != "null") || json.Unmarshal(reply.Result, result) != nil {
		return errors.New("incomplete NZBFast RPC response")
	}
	return nil
}

// OrphanAbsent uses the same strict queue and marker reads as Observe. SAB
// omits hidden history even in ID lookups, so also check the NZBGet facade.
func (client *Client) OrphanAbsent(ctx context.Context, marker, knownID string) (bool, error) {
	observation, err := client.Observe(ctx, marker, knownID)
	if err != nil || observation.Detail != "marker_absent" {
		return false, err
	}
	var known int64
	if knownID != "" {
		suffix, ok := strings.CutPrefix(knownID, "SABnzbd_nzo_nzbfast")
		known, err = strconv.ParseInt(suffix, 10, 64)
		if !ok || err != nil || known <= 0 {
			return false, errors.New("unrecognized NZBFast item ID")
		}
	}
	var history []struct {
		ID   *int64 `json:"NZBID"`
		Name string `json:"NZBName"`
	}
	if err := client.orphanRPC(ctx, "history", "[true]", &history); err != nil {
		return false, err
	}
	for _, row := range history {
		if row.ID == nil || row.Name == "" {
			return false, errors.New("incomplete NZBFast hidden history")
		}
		if row.Name == marker || known != 0 && *row.ID == known {
			return false, nil
		}
	}
	return true, nil
}
