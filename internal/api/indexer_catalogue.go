package api

import (
	"cmp"
	"context"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/acquisition/managed"
)

type indexerCatalogueBackend interface {
	ListIndexerCatalogue(context.Context, gen.ListIndexerCatalogueParams) (gen.IndexerCataloguePage, error)
}

func (s *server) ListIndexerCatalogue(ctx context.Context, req gen.ListIndexerCatalogueRequestObject) (gen.ListIndexerCatalogueResponseObject, error) {
	backend, ok := s.backend.(indexerCatalogueBackend)
	if !ok {
		return nil, &Problem{Status: 501, Code: "not_implemented", Detail: "The tracker catalogue is unavailable."}
	}
	body, err := backend.ListIndexerCatalogue(ctx, req.Params)
	return gen.ListIndexerCatalogue200JSONResponse(body), err
}

func ListManagedIndexerCatalogue(ctx context.Context, service *managed.Service, params gen.ListIndexerCatalogueParams) (gen.IndexerCataloguePage, error) {
	page, err := service.ListIndexerCatalogue(ctx, managed.CatalogueFilter{
		ID: deref(params.Id), Name: deref(params.Q), Language: deref(params.Language), Type: string(deref(params.Type)), Kind: string(deref(params.Kind)),
		Category: deref(params.Category), Supported: params.Supported, Offset: deref(params.Offset), Limit: valueOr(params.Limit, 25),
	})
	result := gen.IndexerCataloguePage{
		FeedAvailable: page.FeedAvailable, FeedEnabled: page.FeedEnabled,
		TotalCount: page.Total, Items: make([]gen.IndexerCatalogueEntry, 0, len(page.Entries)),
	}
	if err != nil {
		return result, ManagedProblem(err)
	}
	for _, entry := range page.Entries {
		item := gen.IndexerCatalogueEntry{
			Id: entry.ID, Name: entry.Name, Language: entry.Language, Type: entry.Type, Categories: entry.Categories,
			Supported: entry.UnsupportedReason == "", RequiredSettings: []gen.IndexerCatalogueSetting{},
		}
		if item.Supported {
			item.BaseUrl = &entry.BaseURL
			if entry.ExtraSearchOrigin != "" {
				item.ExtraSearchOrigin = &entry.ExtraSearchOrigin
			}
			for _, setting := range entry.RequiredSettings {
				item.RequiredSettings = append(item.RequiredSettings, gen.IndexerCatalogueSetting{
					Name: setting.Name, Label: cmp.Or(setting.Label, setting.Name), Secret: setting.Secret(),
				})
			}
		} else {
			item.UnsupportedReason = &entry.UnsupportedReason
		}
		result.Items = append(result.Items, item)
	}
	return result, nil
}
