package api

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/domain/identity/access"

	"github.com/gpdl49/bonnyread/internal/api/gen"
)

// ScopeBackend serves library groups and scoped role assignments (IAM-063)
// after contract validation and route authorisation.
type ScopeBackend interface {
	ListLibraryGroups(context.Context) ([]gen.LibraryGroup, error)
	GetLibraryGroup(ctx context.Context, id string) (gen.LibraryGroup, error)
	CreateLibraryGroup(context.Context, gen.LibraryGroupInput) (gen.LibraryGroup, error)
	ReplaceLibraryGroup(ctx context.Context, id, ifMatch string, input gen.LibraryGroupInput) (gen.LibraryGroup, error)
	DeleteLibraryGroup(ctx context.Context, id, ifMatch string) error
	ListRoleAssignments(ctx context.Context, userID string) ([]gen.RoleAssignment, error)
	CreateRoleAssignment(ctx context.Context, userID string, input gen.RoleAssignmentInput) (gen.RoleAssignment, error)
	DeleteRoleAssignment(ctx context.Context, userID, assignmentID string) error
}

// EventScope lets a backend hide events about rows outside the stream
// principal's scope (IAM-064, IAM-067). Backends without it deliver every
// event the topic filter admits.
type EventScope interface {
	EventVisible(context.Context, access.Principal, Event) (bool, error)
}

func (s *server) scopeBackend() (ScopeBackend, error) {
	backend, ok := s.backend.(ScopeBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not support library groups or role assignments."}
	}
	return backend, nil
}

func (s *server) ListLibraryGroups(ctx context.Context, _ gen.ListLibraryGroupsRequestObject) (gen.ListLibraryGroupsResponseObject, error) {
	backend, err := s.scopeBackend()
	if err != nil {
		return nil, err
	}
	items, err := backend.ListLibraryGroups(ctx)
	return gen.ListLibraryGroups200JSONResponse{Items: items}, err
}

func (s *server) GetLibraryGroup(ctx context.Context, req gen.GetLibraryGroupRequestObject) (gen.GetLibraryGroupResponseObject, error) {
	backend, err := s.scopeBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetLibraryGroup(ctx, req.GroupId.String())
	tag := NamingETag(body.Version)
	return gen.GetLibraryGroup200JSONResponse{Body: body, Headers: gen.GetLibraryGroup200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) CreateLibraryGroup(ctx context.Context, req gen.CreateLibraryGroupRequestObject) (gen.CreateLibraryGroupResponseObject, error) {
	backend, err := s.scopeBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateLibraryGroup(ctx, *req.Body)
	tag := NamingETag(body.Version)
	return gen.CreateLibraryGroup201JSONResponse{Body: body, Headers: gen.CreateLibraryGroup201ResponseHeaders{ETag: &tag}}, err
}

func (s *server) ReplaceLibraryGroup(ctx context.Context, req gen.ReplaceLibraryGroupRequestObject) (gen.ReplaceLibraryGroupResponseObject, error) {
	backend, err := s.scopeBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceLibraryGroup(ctx, req.GroupId.String(), req.Params.IfMatch, *req.Body)
	tag := NamingETag(body.Version)
	return gen.ReplaceLibraryGroup200JSONResponse{Body: body, Headers: gen.ReplaceLibraryGroup200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) DeleteLibraryGroup(ctx context.Context, req gen.DeleteLibraryGroupRequestObject) (gen.DeleteLibraryGroupResponseObject, error) {
	backend, err := s.scopeBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteLibraryGroup204Response{}, backend.DeleteLibraryGroup(ctx, req.GroupId.String(), req.Params.IfMatch)
}

func (s *server) ListRoleAssignments(ctx context.Context, req gen.ListRoleAssignmentsRequestObject) (gen.ListRoleAssignmentsResponseObject, error) {
	backend, err := s.scopeBackend()
	if err != nil {
		return nil, err
	}
	items, err := backend.ListRoleAssignments(ctx, req.UserId.String())
	return gen.ListRoleAssignments200JSONResponse{Items: items}, err
}

func (s *server) CreateRoleAssignment(ctx context.Context, req gen.CreateRoleAssignmentRequestObject) (gen.CreateRoleAssignmentResponseObject, error) {
	backend, err := s.scopeBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateRoleAssignment(s.withStreamCloser(ctx), req.UserId.String(), *req.Body)
	return gen.CreateRoleAssignment201JSONResponse(body), err
}

func (s *server) DeleteRoleAssignment(ctx context.Context, req gen.DeleteRoleAssignmentRequestObject) (gen.DeleteRoleAssignmentResponseObject, error) {
	backend, err := s.scopeBackend()
	if err != nil {
		return nil, err
	}
	if err := backend.DeleteRoleAssignment(s.withStreamCloser(ctx), req.UserId.String(), req.AssignmentId); err != nil {
		return nil, err
	}
	return gen.DeleteRoleAssignment204Response{}, nil
}
