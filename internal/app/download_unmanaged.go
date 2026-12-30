package app

import (
	"context"
	"net/http"

	torrenttransport "github.com/gpdl49/bonnyread/internal/domain/downloads/torrent"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	dlclient "github.com/gpdl49/bonnyread/internal/domain/downloads/client"
	"github.com/gpdl49/bonnyread/internal/domain/downloads/qbittorrent"
)

// maxUnmanagedItems bounds the unmanaged listing.
const maxUnmanagedItems = 1000

// ListUnmanagedDownloadItems lists, live, the items in the torrent client's
// bonnyread category that carry no marker (DLD-037). Reading the client on
// request keeps the list correct on every API node without storing foreign
// items. Adoption (DLD-038) is not built; the item's path is shown so it can
// be imported manually (OPN-015).
func (app *App) ListUnmanagedDownloadItems(ctx context.Context) (gen.UnmanagedDownloadItems, error) {
	out := gen.UnmanagedDownloadItems{Items: []gen.UnmanagedDownloadItem{}}
	connection, err := app.torrentClient(ctx)
	if err != nil || connection == nil || connection.Blackhole != nil {
		// A blackhole has no listing; every completed entry is named by
		// its Download.
		return out, err
	}
	snapshot, err := connection.Adapter.List(ctx, dlclient.ListScope{Kind: dlclient.ScopeOurs})
	if err != nil {
		return out, problem(http.StatusBadGateway, "provider_unavailable", "Could not list the torrent client.")
	}
	return unmanagedItems(snapshot, torrenttransport.MovieClientID), nil
}

func unmanagedItems(snapshot dlclient.Snapshot, clientID string) gen.UnmanagedDownloadItems {
	out := gen.UnmanagedDownloadItems{Items: []gen.UnmanagedDownloadItem{}}
	for _, item := range snapshot.Unmanaged(qbittorrent.Category) {
		if len(out.Items) == maxUnmanagedItems {
			break
		}
		row := gen.UnmanagedDownloadItem{ClientId: clientID, Ref: string(item.Ref), State: string(item.State),
			SizeBytes: max(item.Total, 0)}
		if item.Progress != nil {
			progress := float32(min(max(*item.Progress, 0), 1))
			row.Progress = &progress
		}
		if item.OutputPath != "" {
			path := item.OutputPath
			row.Path = &path
		}
		out.Items = append(out.Items, row)
	}
	return out
}
