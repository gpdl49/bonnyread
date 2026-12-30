package app

import (
	"context"
	"errors"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/downloads"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// ListUnmanagedDownloadItems lists, live, the items in the torrent client's
// bonnyread category that carry no marker (DLD-037). Reading the client on
// request keeps the list correct on every API node without storing foreign
// items. Adoption (DLD-038) is not built; the item's path is shown so it can
// be imported manually (OPN-015).
func (app *App) ListUnmanagedDownloadItems(ctx context.Context) (gen.UnmanagedDownloadItems, error) {
	out := gen.UnmanagedDownloadItems{Items: []gen.UnmanagedDownloadItem{}}

	items, err := downloads.Unmanaged(ctx, app.torrentClient)
	var listErr downloads.UnmanagedListError
	if errors.As(err, &listErr) {
		return out, problem(http.StatusBadGateway, "provider_unavailable", "Could not list the torrent client.")
	}
	if err != nil {
		return out, err
	}
	for _, item := range items {
		out.Items = append(out.Items, gen.UnmanagedDownloadItem{ClientId: item.ClientID, Ref: item.Ref,
			State: item.State, SizeBytes: item.SizeBytes, Path: item.Path, Progress: item.Progress})
	}
	return out, nil
}
