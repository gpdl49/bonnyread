package downloads

import (
	"context"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
)

const maxUnmanagedItems = 1000

type UnmanagedItem struct {
	ClientID, Ref, State string
	SizeBytes            int64
	Path                 *string
	Progress             *float32
}

type UnmanagedListError struct{ Cause error }

func (err UnmanagedListError) Error() string { return err.Cause.Error() }
func (err UnmanagedListError) Unwrap() error { return err.Cause }

func Unmanaged(ctx context.Context, connect func(context.Context) (*torrenttransport.Connection, error)) ([]UnmanagedItem, error) {
	connection, err := connect(ctx)
	if err != nil || connection == nil || connection.Blackhole != nil {
		return nil, err
	}
	snapshot, err := connection.Adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeOurs})
	if err != nil {
		return nil, UnmanagedListError{Cause: err}
	}
	return unmanagedItems(snapshot, torrenttransport.MovieClientID), nil
}

func unmanagedItems(snapshot dlclient.Snapshot, clientID string) []UnmanagedItem {
	out := []UnmanagedItem{}
	for _, item := range snapshot.Unmanaged(qbittorrent.Category) {
		if len(out) == maxUnmanagedItems {
			break
		}
		row := UnmanagedItem{ClientID: clientID, Ref: string(item.Ref), State: string(item.State),
			SizeBytes: max(item.Total, 0)}
		if item.Progress != nil {
			progress := float32(min(max(*item.Progress, 0), 1))
			row.Progress = &progress
		}
		if item.OutputPath != "" {
			path := item.OutputPath
			row.Path = &path
		}
		out = append(out, row)
	}
	return out
}
