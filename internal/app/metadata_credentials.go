package app

import (
	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/sources"
	"github.com/gpdl49/bonnyread/internal/platform/credentials"
	"github.com/gpdl49/bonnyread/internal/platform/projectkeys"
)

func (app *App) Credentials() *credentials.Resolver {
	return credentials.NewResolver(app.store.Catalog)
}

func (app *App) metadataSettings() *sources.Settings {
	return sources.NewSettings(app.Credentials, app.metadataSources, app.auditTransact, app.runMetadataHealth)
}

func (app *App) ListMetadataCredentials(ctx context.Context) (gen.MetadataCredentials, error) {
	rows, err := app.metadataSettings().Credentials(ctx)
	if err != nil {
		return gen.MetadataCredentials{}, err
	}
	return httpapi.MetadataCredentialsBody(rows), nil
}

func (app *App) ReplaceMetadataCredential(ctx context.Context, source gen.MetadataCredentialSource, kind httpapi.MetadataCredentialKind, secret string) (gen.MetadataSourceCredentials, error) {
	row, err := app.metadataSettings().ReplaceCredential(ctx, projectkeys.Source(source), credentials.Kind(kind), secret)
	if err != nil {
		return gen.MetadataSourceCredentials{}, httpapi.MetadataCredentialProblem(err)
	}
	return httpapi.MetadataCredentialBody(row), nil
}

func (app *App) DeleteMetadataCredential(ctx context.Context, source gen.MetadataCredentialSource, kind httpapi.MetadataCredentialKind) error {
	return httpapi.MetadataCredentialProblem(app.metadataSettings().DeleteCredential(ctx, projectkeys.Source(source), credentials.Kind(kind)))
}

func (app *App) TestMetadataCredential(ctx context.Context, source gen.MetadataCredentialSource) (gen.MetadataCredentialTest, error) {
	result, err := app.metadataSettings().TestCredential(ctx, projectkeys.Source(source))
	if err != nil {
		return gen.MetadataCredentialTest{}, httpapi.MetadataCredentialProblem(err)
	}
	return httpapi.MetadataCredentialTestBody(result), nil
}

func (app *App) ListMetadataSources(ctx context.Context) (gen.MetadataSources, error) {
	rows, err := app.metadataSources.ListSources(ctx, app.Credentials())
	if err != nil {
		return gen.MetadataSources{}, err
	}
	return httpapi.MetadataSourcesBody(rows), nil
}
