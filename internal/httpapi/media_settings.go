package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// MediaSettingsBackend serves the per-kind media settings evaluation reads
// (EVL-068) and the TV slot delay links (EVL-073, PRF-073).
type MediaSettingsBackend interface {
	ListMediaSettings(context.Context) (gen.MediaSettingsList, error)
	ReplaceMediaSettings(context.Context, gen.LibraryMediaKind, gen.MediaSettingsInput) (gen.MediaSettings, error)
	ListTVDelaySlots(context.Context) (gen.TVDelaySlots, error)
	ReplaceTVDelaySlot(context.Context, string, gen.DelaySlotInput) (gen.TVDelaySlot, error)
}

func (s *server) mediaSettingsBackend() (MediaSettingsBackend, error) {
	backend, ok := s.backend.(MediaSettingsBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage media settings."}
	}
	return backend, nil
}

func (s *server) ListMediaSettings(ctx context.Context, _ gen.ListMediaSettingsRequestObject) (gen.ListMediaSettingsResponseObject, error) {
	backend, err := s.mediaSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListMediaSettings(ctx)
	return gen.ListMediaSettings200JSONResponse(body), err
}

func (s *server) ReplaceMediaSettings(ctx context.Context, req gen.ReplaceMediaSettingsRequestObject) (gen.ReplaceMediaSettingsResponseObject, error) {
	backend, err := s.mediaSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceMediaSettings(ctx, req.MediaKind, *req.Body)
	return gen.ReplaceMediaSettings200JSONResponse(body), err
}

func (s *server) ListTVDelaySlots(ctx context.Context, _ gen.ListTVDelaySlotsRequestObject) (gen.ListTVDelaySlotsResponseObject, error) {
	backend, err := s.mediaSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListTVDelaySlots(ctx)
	return gen.ListTVDelaySlots200JSONResponse(body), err
}

func (s *server) ReplaceTVDelaySlot(ctx context.Context, req gen.ReplaceTVDelaySlotRequestObject) (gen.ReplaceTVDelaySlotResponseObject, error) {
	backend, err := s.mediaSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceTVDelaySlot(ctx, req.SlotDefinitionId, *req.Body)
	return gen.ReplaceTVDelaySlot200JSONResponse(body), err
}
