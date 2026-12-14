package httpapi

import (
	"context"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// The naming operations are part of the contract ahead of their
// implementation (docs/design/naming-schemes-increment.md). Until the backend
// package lands they answer 501.

func notImplemented() error {
	return &Problem{Status: 501, Code: "not_implemented", Detail: "Naming schemes are not implemented yet."}
}

func (s *server) ListNamingSchemes(context.Context, gen.ListNamingSchemesRequestObject) (gen.ListNamingSchemesResponseObject, error) {
	return nil, notImplemented()
}

func (s *server) CreateNamingScheme(context.Context, gen.CreateNamingSchemeRequestObject) (gen.CreateNamingSchemeResponseObject, error) {
	return nil, notImplemented()
}

func (s *server) CreateNamingSchemeFromSettingsPreview(context.Context, gen.CreateNamingSchemeFromSettingsPreviewRequestObject) (gen.CreateNamingSchemeFromSettingsPreviewResponseObject, error) {
	return nil, notImplemented()
}

func (s *server) GetNamingScheme(context.Context, gen.GetNamingSchemeRequestObject) (gen.GetNamingSchemeResponseObject, error) {
	return nil, notImplemented()
}

func (s *server) ReplaceNamingScheme(context.Context, gen.ReplaceNamingSchemeRequestObject) (gen.ReplaceNamingSchemeResponseObject, error) {
	return nil, notImplemented()
}

func (s *server) DeleteNamingScheme(context.Context, gen.DeleteNamingSchemeRequestObject) (gen.DeleteNamingSchemeResponseObject, error) {
	return nil, notImplemented()
}

func (s *server) PreviewNaming(context.Context, gen.PreviewNamingRequestObject) (gen.PreviewNamingResponseObject, error) {
	return nil, notImplemented()
}

func (s *server) GetNamingAssignment(context.Context, gen.GetNamingAssignmentRequestObject) (gen.GetNamingAssignmentResponseObject, error) {
	return nil, notImplemented()
}

func (s *server) SetNamingAssignment(context.Context, gen.SetNamingAssignmentRequestObject) (gen.SetNamingAssignmentResponseObject, error) {
	return nil, notImplemented()
}

func (s *server) GetRenamePlan(context.Context, gen.GetRenamePlanRequestObject) (gen.GetRenamePlanResponseObject, error) {
	return nil, notImplemented()
}
