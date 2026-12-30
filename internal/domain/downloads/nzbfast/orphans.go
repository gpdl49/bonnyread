package nzbfast

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// EnableOrphanReceipts enables optional, positive provenance for acknowledged
// adds. Configure it before serving. Older jobs and uncertain adds have no
// receipt and can never be reclaimed by this path.
func (client *Client) EnableOrphanReceipts(dir string) { client.orphanReceipts = dir }

type orphanReceipt struct {
	Target   string
	Category string
	ID       string
}

func (client *Client) orphanReceipt(category, id string) orphanReceipt {
	// The target is scoped to the endpoint and the configured instance
	// credential. Rotation conservatively releases no older candidates.
	sum := sha256.Sum256([]byte(client.endpoint.String() + "\x00" + client.key))
	return orphanReceipt{Target: fmt.Sprintf("%x", sum), Category: category, ID: id}
}

// recordOrphanReceipt never changes the result of an acknowledged add. Losing
// the receipt (including in a crash) only keeps the payload.
func (client *Client) recordOrphanReceipt(category, marker, id string) {
	if client.orphanReceipts == "" {
		return
	}
	err := os.MkdirAll(client.orphanReceipts, 0o700)
	if err == nil {
		var f *os.File
		f, err = os.OpenFile(filepath.Join(client.orphanReceipts, marker), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			err = errors.Join(json.NewEncoder(f).Encode(client.orphanReceipt(category, id)), f.Sync(), f.Close())
		}
	}
	if err != nil {
		slog.Warn("Could not record NZBFast payload provenance")
	}
}

func (client *Client) OwnsOrphan(category, marker, knownID string) bool {
	if client.orphanReceipts == "" || !validMarker(marker) || !supportedCategory(category) || knownID == "" {
		return false
	}
	data, err := os.ReadFile(filepath.Join(client.orphanReceipts, marker))
	var receipt orphanReceipt
	return err == nil && json.Unmarshal(data, &receipt) == nil && receipt == client.orphanReceipt(category, knownID)
}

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
