package repo

import (
	"context"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/store"
	"github.com/gpdl49/bonnyread/internal/platform/store/catalogrow"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent/item"
)

// EnsureAuthorityStub records a reference that can be resolved by a P1
// structure authority. Cross-provider references need a known cross-ID first.
func EnsureAuthorityStub(ctx context.Context, tx *store.Tx, kind, provider, namespace, value, name string, now time.Time) (entityID, itemID int64, err error) {
	number, err := strconv.ParseInt(value, 10, 64)
	if err != nil || number <= 0 || value != strconv.FormatInt(number, 10) {
		return 0, 0, nil
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = strings.ToUpper(provider) + " " + value
	}
	switch {
	case kind == "movie" && provider == "tmdb" && namespace == "movie":
		row, err := tx.Catalog.Item.Create().SetKind(item.KindMovie).SetTitle(name).
			SetCleanTitle(catalogrow.CleanTitle(name)).SetSortKey(0).SetCatalogState(item.CatalogStateStub).Save(ctx)
		if err != nil {
			return 0, 0, err
		}
		if err := tx.Catalog.ExternalID.Create().SetItemID(row.ID).SetProvider(provider).SetNamespace(namespace).SetValue(value).Exec(ctx); err != nil {
			return 0, 0, err
		}
		return 0, row.ID, TrackMovieRefresh(ctx, tx, row.ID, now)
	case kind == "tv" && provider == "tvdb" && namespace == "series":
		row, err := catalogrow.CreateTVSeries(ctx, tx.Catalog, catalogrow.TVSeriesInput{TVDBID: number, Title: name})
		if err != nil {
			return 0, 0, err
		}
		return row.ID, 0, row.Update().SetCatalogState("stub").Exec(ctx)
	default:
		return 0, 0, nil
	}
}
