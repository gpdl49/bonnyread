package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// MappingDatasetBackend manages the runtime-downloaded mapping datasets and
// local scene mappings (08-metadata MET-025 to MET-033).
type MappingDatasetBackend interface {
	ListMappingDatasets(context.Context) ([]gen.MappingDataset, error)
	UpdateMappingDataset(context.Context, string, string, gen.MappingDatasetUpdate) (gen.MappingDataset, error)
	RefreshMappingDataset(context.Context, string) (gen.MappingDataset, error)
	ListSceneMappings(context.Context, int64) ([]gen.SceneMapping, error)
	CreateSceneMapping(context.Context, gen.SceneMappingCreate) (gen.SceneMapping, error)
	DeleteSceneMapping(context.Context, int64) error
	ListAnimeIDs(context.Context, int64) ([]gen.AnimeIdMapping, error)
}

func (s *server) mappingDatasetBackend() (MappingDatasetBackend, error) {
	backend, ok := s.backend.(MappingDatasetBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage mapping datasets."}
	}
	return backend, nil
}

func (s *server) ListMappingDatasets(ctx context.Context, _ gen.ListMappingDatasetsRequestObject) (gen.ListMappingDatasetsResponseObject, error) {
	backend, err := s.mappingDatasetBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListMappingDatasets(ctx)
	return gen.ListMappingDatasets200JSONResponse(body), err
}

func (s *server) UpdateMappingDataset(ctx context.Context, req gen.UpdateMappingDatasetRequestObject) (gen.UpdateMappingDatasetResponseObject, error) {
	backend, err := s.mappingDatasetBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.UpdateMappingDataset(ctx, req.Dataset, req.Params.IfMatch, *req.Body)
	return gen.UpdateMappingDataset202JSONResponse(body), err
}

func (s *server) RefreshMappingDataset(ctx context.Context, req gen.RefreshMappingDatasetRequestObject) (gen.RefreshMappingDatasetResponseObject, error) {
	backend, err := s.mappingDatasetBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.RefreshMappingDataset(ctx, req.Dataset)
	return gen.RefreshMappingDataset202JSONResponse(body), err
}

func (s *server) ListSceneMappings(ctx context.Context, req gen.ListSceneMappingsRequestObject) (gen.ListSceneMappingsResponseObject, error) {
	backend, err := s.mappingDatasetBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListSceneMappings(ctx, req.Params.TvdbId)
	return gen.ListSceneMappings200JSONResponse(body), err
}

func (s *server) CreateSceneMapping(ctx context.Context, req gen.CreateSceneMappingRequestObject) (gen.CreateSceneMappingResponseObject, error) {
	backend, err := s.mappingDatasetBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateSceneMapping(ctx, *req.Body)
	return gen.CreateSceneMapping201JSONResponse(body), err
}

func (s *server) DeleteSceneMapping(ctx context.Context, req gen.DeleteSceneMappingRequestObject) (gen.DeleteSceneMappingResponseObject, error) {
	backend, err := s.mappingDatasetBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteSceneMapping204Response{}, backend.DeleteSceneMapping(ctx, req.MappingId)
}

func (s *server) ListAnimeIds(ctx context.Context, req gen.ListAnimeIdsRequestObject) (gen.ListAnimeIdsResponseObject, error) {
	backend, err := s.mappingDatasetBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListAnimeIDs(ctx, req.Params.TvdbId)
	return gen.ListAnimeIds200JSONResponse(body), err
}
