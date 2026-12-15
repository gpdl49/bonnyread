package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// RootFolderBackend supplies the movie root catalog to the authenticated API.
type RootFolderBackend interface {
	ListRootFolders(context.Context) (gen.RootFolders, error)
	GetRootFolder(context.Context, string) (gen.RootFolderResource, error)
	CreateRootFolder(context.Context, gen.RootFolderCreateInput) (gen.RootFolderResource, error)
	ReplaceRootFolder(context.Context, string, string, gen.RootFolderUpdateInput) (gen.RootFolderResource, error)
	DeleteRootFolder(context.Context, string, string) error
}

func (s *server) rootFolderBackend() (RootFolderBackend, error) {
	backend, ok := s.backend.(RootFolderBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not support root folders."}
	}
	return backend, nil
}

func (s *server) ListRootFolders(ctx context.Context, _ gen.ListRootFoldersRequestObject) (gen.ListRootFoldersResponseObject, error) {
	backend, err := s.rootFolderBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListRootFolders(ctx)
	return gen.ListRootFolders200JSONResponse(body), err
}

func (s *server) GetRootFolder(ctx context.Context, req gen.GetRootFolderRequestObject) (gen.GetRootFolderResponseObject, error) {
	backend, err := s.rootFolderBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetRootFolder(ctx, req.RootId)
	tag := NamingETag(body.Version)
	return gen.GetRootFolder200JSONResponse{Body: body, Headers: gen.GetRootFolder200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) CreateRootFolder(ctx context.Context, req gen.CreateRootFolderRequestObject) (gen.CreateRootFolderResponseObject, error) {
	backend, err := s.rootFolderBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateRootFolder(ctx, *req.Body)
	tag := NamingETag(body.Version)
	return gen.CreateRootFolder201JSONResponse{Body: body, Headers: gen.CreateRootFolder201ResponseHeaders{ETag: &tag}}, err
}

func (s *server) ReplaceRootFolder(ctx context.Context, req gen.ReplaceRootFolderRequestObject) (gen.ReplaceRootFolderResponseObject, error) {
	backend, err := s.rootFolderBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceRootFolder(ctx, req.RootId, req.Params.IfMatch, *req.Body)
	tag := NamingETag(body.Version)
	return gen.ReplaceRootFolder200JSONResponse{Body: body, Headers: gen.ReplaceRootFolder200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) DeleteRootFolder(ctx context.Context, req gen.DeleteRootFolderRequestObject) (gen.DeleteRootFolderResponseObject, error) {
	backend, err := s.rootFolderBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteRootFolder204Response{}, backend.DeleteRootFolder(ctx, req.RootId, req.Params.IfMatch)
}
