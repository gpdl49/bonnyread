package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

type identitySettingsBackend interface {
	GetIdentitySettings(context.Context) (gen.IdentitySettings, error)
	ReplaceIdentitySettings(context.Context, gen.IdentitySettingsInput) (gen.IdentitySettings, error)
}

func (s *server) identitySettingsBackend() (identitySettingsBackend, error) {
	backend, ok := s.backend.(identitySettingsBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage identity settings."}
	}
	return backend, nil
}

func (s *server) GetIdentitySettings(ctx context.Context, _ gen.GetIdentitySettingsRequestObject) (gen.GetIdentitySettingsResponseObject, error) {
	backend, err := s.identitySettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetIdentitySettings(ctx)
	return gen.GetIdentitySettings200JSONResponse(body), err
}

func (s *server) ReplaceIdentitySettings(ctx context.Context, req gen.ReplaceIdentitySettingsRequestObject) (gen.ReplaceIdentitySettingsResponseObject, error) {
	backend, err := s.identitySettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceIdentitySettings(ctx, *req.Body)
	return gen.ReplaceIdentitySettings200JSONResponse(body), err
}
