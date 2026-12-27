package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// seedingRulesBackend serves the seeding manager's rules (05-downloads §14).
type seedingRulesBackend interface {
	GetSeedingRules(context.Context) (gen.SeedingRules, error)
	ReplaceSeedingRules(context.Context, gen.SeedingRules) (gen.SeedingRules, error)
}

func (s *server) seedingRulesBackend() (seedingRulesBackend, error) {
	backend, ok := s.backend.(seedingRulesBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "Seeding rules are unavailable."}
	}
	return backend, nil
}

func (s *server) GetSeedingRules(ctx context.Context, _ gen.GetSeedingRulesRequestObject) (gen.GetSeedingRulesResponseObject, error) {
	backend, err := s.seedingRulesBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetSeedingRules(ctx)
	return gen.GetSeedingRules200JSONResponse(body), err
}

func (s *server) ReplaceSeedingRules(ctx context.Context, req gen.ReplaceSeedingRulesRequestObject) (gen.ReplaceSeedingRulesResponseObject, error) {
	backend, err := s.seedingRulesBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceSeedingRules(ctx, *req.Body)
	return gen.ReplaceSeedingRules200JSONResponse(body), err
}
