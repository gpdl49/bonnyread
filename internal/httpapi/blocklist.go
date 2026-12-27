package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// blocklistBackend serves blocklist expiry (DLD-091): per entry and per
// reason.
type blocklistBackend interface {
	UpdateBlocklistEntry(context.Context, int64, gen.BlocklistEntryUpdate) (gen.BlocklistEntry, error)
	GetBlocklistExpiryRules(context.Context) (gen.BlocklistExpiryRules, error)
	ReplaceBlocklistExpiryRules(context.Context, gen.BlocklistExpiryRules) (gen.BlocklistExpiryRules, error)
}

func (s *server) blocklistBackend() (blocklistBackend, error) {
	backend, ok := s.backend.(blocklistBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "Blocklist expiry is unavailable."}
	}
	return backend, nil
}

func (s *server) UpdateBlocklistEntry(ctx context.Context, req gen.UpdateBlocklistEntryRequestObject) (gen.UpdateBlocklistEntryResponseObject, error) {
	backend, err := s.blocklistBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.UpdateBlocklistEntry(ctx, req.EntryId, *req.Body)
	return gen.UpdateBlocklistEntry200JSONResponse(body), err
}

func (s *server) GetBlocklistExpiryRules(ctx context.Context, _ gen.GetBlocklistExpiryRulesRequestObject) (gen.GetBlocklistExpiryRulesResponseObject, error) {
	backend, err := s.blocklistBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetBlocklistExpiryRules(ctx)
	return gen.GetBlocklistExpiryRules200JSONResponse(body), err
}

func (s *server) ReplaceBlocklistExpiryRules(ctx context.Context, req gen.ReplaceBlocklistExpiryRulesRequestObject) (gen.ReplaceBlocklistExpiryRulesResponseObject, error) {
	backend, err := s.blocklistBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceBlocklistExpiryRules(ctx, *req.Body)
	return gen.ReplaceBlocklistExpiryRules200JSONResponse(body), err
}
