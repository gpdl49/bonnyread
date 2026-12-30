package app

import (
	"github.com/gpdl49/bonnyread/internal/kinds/tv"

	"context"

	httpapi "github.com/gpdl49/bonnyread/internal/api"
	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/metadata/mappings"
	"github.com/gpdl49/bonnyread/internal/platform/httpx/settings"
)

var _ httpapi.MappingDatasetBackend = (*App)(nil)

func (app *App) mappingService() *mappings.Service {
	return mappings.NewService(app.store, app.auditTransact, settings.DefaultProxy(app.store.Catalog, settings.Feeds()), tv.ProjectAllSceneMappings)
}

func (app *App) ListMappingDatasets(ctx context.Context) ([]gen.MappingDataset, error) {
	rows, err := app.mappingService().ListMappingDatasets(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]gen.MappingDataset, 0, len(rows))
	for _, row := range rows {
		out = append(out, httpapi.MappingDatasetBody(row))
	}
	return out, nil
}

func (app *App) UpdateMappingDataset(ctx context.Context, id, tag string, input gen.MappingDatasetUpdate) (gen.MappingDataset, error) {
	row, err := app.mappingService().UpdateMappingDataset(ctx, id, func(version int) bool { return tag == httpapi.NamingETag(version) }, mappings.DatasetUpdate{
		Enabled: input.Enabled, Follow: input.Follow, RepoURL: input.RepoUrl, Path: input.Path, Ref: input.Ref,
		PinnedCommit: input.PinnedCommit, PinnedSha256: input.PinnedSha256, RefreshIntervalMinutes: input.RefreshIntervalMinutes,
	})
	return httpapi.MappingDatasetBody(row), httpapi.MappingDatasetProblem(err)
}

func (app *App) RefreshMappingDataset(ctx context.Context, id string) (gen.MappingDataset, error) {
	row, err := app.mappingService().RefreshMappingDataset(ctx, id)
	return httpapi.MappingDatasetBody(row), httpapi.MappingDatasetProblem(err)
}

func (app *App) ListSceneMappings(ctx context.Context, tvdbID int64) ([]gen.SceneMapping, error) {
	rows, err := app.mappingService().ListSceneMappings(ctx, tvdbID)
	if err != nil {
		return nil, err
	}
	out := make([]gen.SceneMapping, 0, len(rows))
	for _, row := range rows {
		out = append(out, httpapi.SceneMappingBody(row))
	}
	return out, nil
}

func (app *App) CreateSceneMapping(ctx context.Context, input gen.SceneMappingCreate) (gen.SceneMapping, error) {
	row, err := app.mappingService().CreateSceneMapping(ctx, httpapi.SceneMappingInput(input))
	return httpapi.SceneMappingBody(row), httpapi.MappingDatasetProblem(err)
}

func (app *App) DeleteSceneMapping(ctx context.Context, id int64) error {
	return httpapi.MappingDatasetProblem(app.mappingService().DeleteSceneMapping(ctx, id))
}

func (app *App) ListAnimeIDs(ctx context.Context, tvdbID int64) ([]gen.AnimeIdMapping, error) {
	rows, err := app.mappingService().ListAnimeIDs(ctx, tvdbID)
	if err != nil {
		return nil, httpapi.MappingDatasetProblem(err)
	}
	return httpapi.AnimeIDsBody(rows), nil
}
