package app

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/domain/metadata/sources"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	requestapi "github.com/gpdl49/bonnyread/internal/api/requestadapter"
	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

// Discover runs a discovery read for a principal with discover:read for the
// kind (MET-100) and joins the results' TMDb IDs against the catalog for
// library status (MET-102). Status is given only when the principal's
// library:read covers every library group of the kind; otherwise it is
// withheld for every result, so the answer does not depend on scope (IAM-064).
func (app *App) Discover(ctx context.Context, operation string, query requestapi.DiscoveryQuery) (gen.DiscoveryPage, error) {
	kind := access.KindMovie
	if query.Kind == metadata.Series {
		kind = access.KindTV
	}
	p := requestPrincipal(ctx)
	if err := httpapi.AuthorizeDiscover(p, kind); err != nil {
		return gen.DiscoveryPage{}, requestapi.RecordDenied(ctx, app.AuditDenied, operation, err)
	}
	page, err := app.metadataSources.Discover(ctx, sources.DiscoveryQuery(query))
	if err != nil {
		return gen.DiscoveryPage{}, httpapi.MetadataDiscoveryProblem(err)
	}
	if all, _ := access.ScopeFilter(p, "library:read").LibraryGroups(kind); !all {
		return httpapi.MetadataDiscoveryBody(page, nil), nil
	}
	ids := make([]string, 0, len(page.Items))
	for _, item := range page.Items {
		ids = append(ids, item.Ref.ID)
	}
	statuses, err := sources.LibraryStatus(ctx, app.store.Catalog, query.Kind, ids)
	if err != nil {
		return gen.DiscoveryPage{}, err
	}
	return httpapi.MetadataDiscoveryBody(page, statuses), nil
}
