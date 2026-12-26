package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// PresetBackend serves the naming, media-settings and quality-size presets of
// the linked profile databases (07-profiles PRF-107). A nil media kind lists
// every preset. Applying one copies it into the server's settings once
// (PRF-110).
type PresetBackend interface {
	ListNamingPresets(context.Context, *string) (gen.NamingPresets, error)
	ListMediaSettingsPresets(context.Context, *string) (gen.MediaSettingsPresets, error)
	ListQualitySizePresets(context.Context, *string) (gen.QualitySizePresets, error)
	ApplyNamingPreset(context.Context, int64) (gen.NamingPresetApplyResult, error)
	ApplyMediaSettingsPreset(context.Context, int64) (gen.MediaSettingsPresetApplyResult, error)
	ApplyQualitySizePreset(context.Context, int64) (gen.QualitySizePresetApplyResult, error)
}

func (s *server) presetBackend() (PresetBackend, error) {
	backend, ok := s.backend.(PresetBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not support profile presets."}
	}
	return backend, nil
}

func (s *server) ListNamingPresets(ctx context.Context, req gen.ListNamingPresetsRequestObject) (gen.ListNamingPresetsResponseObject, error) {
	backend, err := s.presetBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListNamingPresets(ctx, req.Params.MediaKind)
	return gen.ListNamingPresets200JSONResponse(body), err
}

func (s *server) ListMediaSettingsPresets(ctx context.Context, req gen.ListMediaSettingsPresetsRequestObject) (gen.ListMediaSettingsPresetsResponseObject, error) {
	backend, err := s.presetBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListMediaSettingsPresets(ctx, req.Params.MediaKind)
	return gen.ListMediaSettingsPresets200JSONResponse(body), err
}

func (s *server) ListQualitySizePresets(ctx context.Context, req gen.ListQualitySizePresetsRequestObject) (gen.ListQualitySizePresetsResponseObject, error) {
	backend, err := s.presetBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListQualitySizePresets(ctx, req.Params.MediaKind)
	return gen.ListQualitySizePresets200JSONResponse(body), err
}

func (s *server) ApplyNamingPreset(ctx context.Context, req gen.ApplyNamingPresetRequestObject) (gen.ApplyNamingPresetResponseObject, error) {
	backend, err := s.presetBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ApplyNamingPreset(ctx, req.PresetId)
	return gen.ApplyNamingPreset200JSONResponse(body), err
}

func (s *server) ApplyMediaSettingsPreset(ctx context.Context, req gen.ApplyMediaSettingsPresetRequestObject) (gen.ApplyMediaSettingsPresetResponseObject, error) {
	backend, err := s.presetBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ApplyMediaSettingsPreset(ctx, req.PresetId)
	return gen.ApplyMediaSettingsPreset200JSONResponse(body), err
}

func (s *server) ApplyQualitySizePreset(ctx context.Context, req gen.ApplyQualitySizePresetRequestObject) (gen.ApplyQualitySizePresetResponseObject, error) {
	backend, err := s.presetBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ApplyQualitySizePreset(ctx, req.PresetId)
	return gen.ApplyQualitySizePreset200JSONResponse(body), err
}
