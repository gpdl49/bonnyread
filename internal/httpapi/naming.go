package httpapi

import (
	"context"
	"net/http"
	"strconv"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// NamingBackend handles the typed naming requests after contract validation
// and authentication. Backends focused on other API areas can omit it.
type NamingBackend interface {
	ListNamingSchemes(context.Context) (gen.NamingSchemes, error)
	CreateNamingScheme(context.Context, gen.NamingSchemeInput) (gen.NamingScheme, error)
	CreateNamingSchemeFromSettingsPreview(context.Context, gen.NamingSchemeFromPreview) (gen.NamingSchemeImport, error)
	GetNamingScheme(context.Context, string) (gen.NamingScheme, error)
	ReplaceNamingScheme(context.Context, string, string, gen.NamingSchemeInput) (gen.NamingScheme, error)
	DeleteNamingScheme(context.Context, string) error
	PreviewNaming(context.Context, gen.NamingPreviewRequest) (gen.NamingPreview, error)
	GetNamingAssignment(context.Context) (gen.NamingAssignment, error)
	SetNamingAssignment(context.Context, gen.NamingAssignmentInput) (gen.NamingAssignment, error)
	GetRenamePlan(context.Context) (gen.RenamePlan, error)
}

func (s *server) namingBackend() (NamingBackend, error) {
	backend, ok := s.backend.(NamingBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not support naming schemes."}
	}
	return backend, nil
}

func NamingETag(version int) string {
	return strconv.Quote(strconv.Itoa(version))
}

func (s *server) ListNamingSchemes(ctx context.Context, _ gen.ListNamingSchemesRequestObject) (gen.ListNamingSchemesResponseObject, error) {
	backend, err := s.namingBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListNamingSchemes(ctx)
	return gen.ListNamingSchemes200JSONResponse(body), err
}

func (s *server) CreateNamingScheme(ctx context.Context, req gen.CreateNamingSchemeRequestObject) (gen.CreateNamingSchemeResponseObject, error) {
	backend, err := s.namingBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateNamingScheme(ctx, *req.Body)
	tag := NamingETag(body.Version)
	return gen.CreateNamingScheme201JSONResponse{Body: body, Headers: gen.CreateNamingScheme201ResponseHeaders{ETag: &tag}}, err
}

func (s *server) CreateNamingSchemeFromSettingsPreview(ctx context.Context, req gen.CreateNamingSchemeFromSettingsPreviewRequestObject) (gen.CreateNamingSchemeFromSettingsPreviewResponseObject, error) {
	backend, err := s.namingBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateNamingSchemeFromSettingsPreview(ctx, *req.Body)
	tag := NamingETag(body.Scheme.Version)
	return gen.CreateNamingSchemeFromSettingsPreview201JSONResponse{Body: body, Headers: gen.CreateNamingSchemeFromSettingsPreview201ResponseHeaders{ETag: &tag}}, err
}

func (s *server) GetNamingScheme(ctx context.Context, req gen.GetNamingSchemeRequestObject) (gen.GetNamingSchemeResponseObject, error) {
	backend, err := s.namingBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetNamingScheme(ctx, req.SchemeId)
	tag := NamingETag(body.Version)
	return gen.GetNamingScheme200JSONResponse{Body: body, Headers: gen.GetNamingScheme200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) ReplaceNamingScheme(ctx context.Context, req gen.ReplaceNamingSchemeRequestObject) (gen.ReplaceNamingSchemeResponseObject, error) {
	backend, err := s.namingBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceNamingScheme(ctx, req.SchemeId, req.Params.IfMatch, *req.Body)
	tag := NamingETag(body.Version)
	return gen.ReplaceNamingScheme200JSONResponse{Body: body, Headers: gen.ReplaceNamingScheme200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) DeleteNamingScheme(ctx context.Context, req gen.DeleteNamingSchemeRequestObject) (gen.DeleteNamingSchemeResponseObject, error) {
	backend, err := s.namingBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteNamingScheme204Response{}, backend.DeleteNamingScheme(ctx, req.SchemeId)
}

func (s *server) PreviewNaming(ctx context.Context, req gen.PreviewNamingRequestObject) (gen.PreviewNamingResponseObject, error) {
	backend, err := s.namingBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.PreviewNaming(ctx, *req.Body)
	return gen.PreviewNaming200JSONResponse(body), err
}

func (s *server) GetNamingAssignment(ctx context.Context, _ gen.GetNamingAssignmentRequestObject) (gen.GetNamingAssignmentResponseObject, error) {
	backend, err := s.namingBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetNamingAssignment(ctx)
	return gen.GetNamingAssignment200JSONResponse(body), err
}

func (s *server) SetNamingAssignment(ctx context.Context, req gen.SetNamingAssignmentRequestObject) (gen.SetNamingAssignmentResponseObject, error) {
	backend, err := s.namingBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.SetNamingAssignment(ctx, *req.Body)
	return gen.SetNamingAssignment200JSONResponse(body), err
}

func (s *server) GetRenamePlan(ctx context.Context, _ gen.GetRenamePlanRequestObject) (gen.GetRenamePlanResponseObject, error) {
	backend, err := s.namingBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetRenamePlan(ctx)
	return gen.GetRenamePlan200JSONResponse(body), err
}
