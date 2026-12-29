package nzbfast

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
)

// Remove deletes the queue and history items of one marker (DLD-104), with
// their files when deleteData is set, and reports whether it found any. Only
// rows named by the marker are ever deleted. An item that is already gone is
// not an error. The queue goes first, so a job that finishes meanwhile is
// still found in the history.
func (client *Client) Remove(ctx context.Context, marker, knownID string, deleteData bool) (bool, error) {
	if !validMarker(marker) {
		return false, errors.New("invalid download marker")
	}
	queue, err := client.queue(ctx)
	if err != nil {
		return false, err
	}
	found := false
	for _, row := range queue {
		if row.Name != marker {
			continue
		}
		found = true
		if err := client.delete(ctx, "queue", row.ID, deleteData); err != nil {
			return found, err
		}
	}
	history, err := client.markerHistory(ctx, marker, knownID)
	if err != nil {
		return found, err
	}
	deleted := map[string]bool{}
	for _, row := range history {
		if row.Name != marker || deleted[row.ID] {
			continue
		}
		found, deleted[row.ID] = true, true
		if err := client.delete(ctx, "history", row.ID, deleteData); err != nil {
			return found, err
		}
	}
	return found, nil
}

func (client *Client) delete(ctx context.Context, mode, id string, deleteData bool) error {
	files := "0"
	if deleteData {
		files = "1"
	}
	var result struct {
		Status *bool `json:"status"`
	}
	params := url.Values{"mode": {mode}, "name": {"delete"}, "value": {id}, "del_files": {files}}
	if err := client.request(ctx, http.MethodGet, params, "", nil, &result); err != nil {
		return err
	}
	if result.Status == nil || !*result.Status {
		return errors.New("NZBFast did not acknowledge the delete")
	}
	return nil
}

// queue reads the whole queue.
func (client *Client) queue(ctx context.Context) ([]Row, error) {
	var queued struct {
		Queue *snapshot `json:"queue"`
	}
	params := url.Values{"mode": {"queue"}, "limit": {"500"}}
	if err := client.request(ctx, http.MethodGet, params, "", nil, &queued); err != nil {
		return nil, err
	}
	return queued.Queue.rows(true)
}

// markerHistory reads the history rows matching the marker, and the row of
// knownID however old it is.
func (client *Client) markerHistory(ctx context.Context, marker, knownID string) ([]Row, error) {
	params := url.Values{"mode": {"history"}, "search": {marker}, "limit": {"500"}}
	history, err := client.history(ctx, http.MethodGet, params, nil)
	if err != nil || knownID == "" {
		return history, err
	}
	data, err := json.Marshal(map[string]string{"nzo_ids": knownID})
	if err != nil {
		return nil, err
	}
	targeted, err := client.history(ctx, http.MethodPost, url.Values{"mode": {"history"}}, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	return append(history, targeted...), nil
}
