package nzbfast

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/url"
	"strconv"
)

// AvailableBytes reads the optional output-filesystem capacity. The pinned
// source reports both disks in decimal GB on the same filesystem:
// https://github.com/nzbfast/nzbfast/blob/370da775361e29a9fb0d490f4750df899ea56c92/crates/nzbfast-api/src/api/system.rs#L889-L916
func (client *Client) AvailableBytes(ctx context.Context) (*int64, error) {
	var result struct {
		Status struct {
			First  json.RawMessage `json:"diskspace1"`
			Second json.RawMessage `json:"diskspace2"`
		} `json:"status"`
	}
	if err := client.request(ctx, http.MethodGet, url.Values{"mode": {"status"}}, "", nil, &result); err != nil {
		return nil, err
	}
	first, second := reportedBytes(result.Status.First), reportedBytes(result.Status.Second)
	switch {
	case first == nil:
		return second, nil
	case second != nil && *second < *first:
		return second, nil
	default:
		return first, nil
	}
}

func reportedBytes(raw json.RawMessage) *int64 {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		text = string(raw)
	}
	gb, err := strconv.ParseFloat(text, 64)
	if bytes := gb * 1e9; err == nil && bytes >= 0 && bytes < math.MaxInt64 {
		result := int64(math.Round(bytes))
		return &result
	}
	return nil
}
