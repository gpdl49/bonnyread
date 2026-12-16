package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// ScanBackend runs library scans and reports their results (06-import.md
// §18). Implementations apply the caller's library scope.
type ScanBackend interface {
	ScanRootFolder(ctx context.Context, rootID string, mode gen.LibraryScanRequestMode) (gen.LibraryScanAccepted, error)
	ListLibraryScans(context.Context) (gen.LibraryScanList, error)
	ListMissingFiles(ctx context.Context, rootID string) (gen.MissingFileList, error)
	ListUnmappedFiles(ctx context.Context, rootID string) (gen.UnmappedFileList, error)
}

func (s *server) scanBackend() (ScanBackend, error) {
	backend, ok := s.backend.(ScanBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not scan libraries."}
	}
	return backend, nil
}

func (s *server) ScanRootFolder(ctx context.Context, req gen.ScanRootFolderRequestObject) (gen.ScanRootFolderResponseObject, error) {
	backend, err := s.scanBackend()
	if err != nil {
		return nil, err
	}
	mode := gen.LibraryScanRequestFull
	if req.Body != nil && req.Body.Mode != nil {
		mode = *req.Body.Mode
	}
	body, err := backend.ScanRootFolder(ctx, req.RootId, mode)
	return gen.ScanRootFolder202JSONResponse(body), err
}

func (s *server) ListLibraryScans(ctx context.Context, _ gen.ListLibraryScansRequestObject) (gen.ListLibraryScansResponseObject, error) {
	backend, err := s.scanBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListLibraryScans(ctx)
	return gen.ListLibraryScans200JSONResponse(body), err
}

func (s *server) ListMissingFiles(ctx context.Context, req gen.ListMissingFilesRequestObject) (gen.ListMissingFilesResponseObject, error) {
	backend, err := s.scanBackend()
	if err != nil {
		return nil, err
	}
	var root string
	if req.Params.RootId != nil {
		root = *req.Params.RootId
	}
	body, err := backend.ListMissingFiles(ctx, root)
	return gen.ListMissingFiles200JSONResponse(body), err
}

func (s *server) ListUnmappedFiles(ctx context.Context, req gen.ListUnmappedFilesRequestObject) (gen.ListUnmappedFilesResponseObject, error) {
	backend, err := s.scanBackend()
	if err != nil {
		return nil, err
	}
	var root string
	if req.Params.RootId != nil {
		root = *req.Params.RootId
	}
	body, err := backend.ListUnmappedFiles(ctx, root)
	return gen.ListUnmappedFiles200JSONResponse(body), err
}
