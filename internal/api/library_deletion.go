package api

import (
	"context"
	"errors"
	"io/fs"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/domain/importing"
	"github.com/gpdl49/bonnyread/internal/domain/importing/placement"
	"github.com/gpdl49/bonnyread/internal/platform/store/ent"
)

type libraryDeletionBackend interface {
	DeleteLibraryFile(context.Context, int64, bool) error
	ClearLibrarySearchHold(context.Context, int64) error
}

func (s *server) DeleteLibraryFile(ctx context.Context, req gen.DeleteLibraryFileRequestObject) (gen.DeleteLibraryFileResponseObject, error) {
	backend, ok := s.backend.(libraryDeletionBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "Library deletion is unavailable."}
	}
	err := backend.DeleteLibraryFile(ctx, req.FileId, req.Params.SearchAgain != nil && *req.Params.SearchAgain)
	return gen.DeleteLibraryFile204Response{}, LibraryDeletionProblem(err)
}

func (s *server) ClearLibrarySearchHold(ctx context.Context, req gen.ClearLibrarySearchHoldRequestObject) (gen.ClearLibrarySearchHoldResponseObject, error) {
	backend, ok := s.backend.(libraryDeletionBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "Library deletion is unavailable."}
	}
	err := backend.ClearLibrarySearchHold(ctx, req.ItemSlotId)
	if ent.IsNotFound(err) {
		err = &Problem{Status: http.StatusNotFound, Code: "not_found", Detail: "Library slot not found."}
	}
	return gen.ClearLibrarySearchHold204Response{}, err
}

func LibraryDeletionProblem(err error) error {
	switch {
	case ent.IsNotFound(err):
		return &Problem{Status: http.StatusNotFound, Code: "not_found", Detail: "Library file not found."}
	case errors.Is(err, importing.ErrFileIsSeeding):
		return &Problem{Status: http.StatusConflict, Code: "file_is_seeding", Detail: "A torrent is seeding directly from this library file."}
	case errors.Is(err, importing.ErrFileImporting):
		return &Problem{Status: http.StatusConflict, Code: "file_importing", Detail: "An unfinished import uses this library file. Retry after the import settles."}
	case errors.Is(err, placement.ErrConflict), errors.Is(err, importing.ErrMutationRejected), errors.Is(err, fs.ErrNotExist):
		return &Problem{Status: http.StatusConflict, Code: "file_changed", Detail: "The library file or its root changed. Refresh the library before retrying."}
	default:
		return err
	}
}
