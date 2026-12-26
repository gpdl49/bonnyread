package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// TVLibraryImportBackend proposes and confirms in-place adoption of existing
// TV series folders (06-import.md IMP-084 to IMP-086).
type TVLibraryImportBackend interface {
	ListTVLibraryImportProposals(ctx context.Context, rootID string) (gen.TVLibraryImportProposals, error)
	ConfirmTVLibraryImport(ctx context.Context, input gen.TVLibraryImportConfirmation) (gen.TVLibraryImportResult, error)
}

func (s *server) tvLibraryImportBackend() (TVLibraryImportBackend, error) {
	backend, ok := s.backend.(TVLibraryImportBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not import TV libraries."}
	}
	return backend, nil
}

func (s *server) ListTVLibraryImportProposals(ctx context.Context, req gen.ListTVLibraryImportProposalsRequestObject) (gen.ListTVLibraryImportProposalsResponseObject, error) {
	backend, err := s.tvLibraryImportBackend()
	if err != nil {
		return nil, err
	}
	var root string
	if req.Params.RootId != nil {
		root = *req.Params.RootId
	}
	body, err := backend.ListTVLibraryImportProposals(ctx, root)
	return gen.ListTVLibraryImportProposals200JSONResponse(body), err
}

func (s *server) ConfirmTVLibraryImport(ctx context.Context, req gen.ConfirmTVLibraryImportRequestObject) (gen.ConfirmTVLibraryImportResponseObject, error) {
	backend, err := s.tvLibraryImportBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ConfirmTVLibraryImport(ctx, *req.Body)
	return gen.ConfirmTVLibraryImport200JSONResponse(body), err
}
