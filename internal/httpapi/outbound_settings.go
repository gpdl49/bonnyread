package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

type OutboundSettingsBackend interface {
	GetNotificationOutboundAssignment(context.Context, string) (gen.OutboundNotificationAssignment, error)
	UpdateNotificationOutboundAssignment(context.Context, string, string, gen.OutboundNotificationAssignmentUpdate) (gen.OutboundNotificationAssignment, error)
	GetIndexerOutboundAssignment(context.Context, string) (gen.OutboundIndexerAssignment, error)
	UpdateIndexerOutboundAssignment(context.Context, string, string, gen.OutboundIndexerAssignmentUpdate) (gen.OutboundIndexerAssignment, error)
	ListOutboundProxies(context.Context) ([]gen.OutboundProxy, error)
	CreateOutboundProxy(context.Context, gen.OutboundProxyCreate) (gen.OutboundProxy, error)
	UpdateOutboundProxy(context.Context, string, string, gen.OutboundProxyUpdate) (gen.OutboundProxy, error)
	DeleteOutboundProxy(context.Context, string, string) error
	ListOutboundSolvers(context.Context) ([]gen.OutboundSolver, error)
	CreateOutboundSolver(context.Context, gen.OutboundSolverCreate) (gen.OutboundSolver, error)
	UpdateOutboundSolver(context.Context, string, string, gen.OutboundSolverUpdate) (gen.OutboundSolver, error)
	DeleteOutboundSolver(context.Context, string, string) error
}

func (s *server) outboundSettingsBackend() (OutboundSettingsBackend, error) {
	backend, ok := s.backend.(OutboundSettingsBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage outbound HTTP settings."}
	}
	return backend, nil
}

func (s *server) ListOutboundProxies(ctx context.Context, _ gen.ListOutboundProxiesRequestObject) (gen.ListOutboundProxiesResponseObject, error) {
	backend, err := s.outboundSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListOutboundProxies(ctx)
	return gen.ListOutboundProxies200JSONResponse(body), err
}

func (s *server) CreateOutboundProxy(ctx context.Context, req gen.CreateOutboundProxyRequestObject) (gen.CreateOutboundProxyResponseObject, error) {
	backend, err := s.outboundSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateOutboundProxy(ctx, *req.Body)
	return gen.CreateOutboundProxy201JSONResponse(body), err
}

func (s *server) UpdateOutboundProxy(ctx context.Context, req gen.UpdateOutboundProxyRequestObject) (gen.UpdateOutboundProxyResponseObject, error) {
	backend, err := s.outboundSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.UpdateOutboundProxy(ctx, req.Id.String(), req.Params.IfMatch, *req.Body)
	return gen.UpdateOutboundProxy200JSONResponse(body), err
}

func (s *server) DeleteOutboundProxy(ctx context.Context, req gen.DeleteOutboundProxyRequestObject) (gen.DeleteOutboundProxyResponseObject, error) {
	backend, err := s.outboundSettingsBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteOutboundProxy204Response{}, backend.DeleteOutboundProxy(ctx, req.Id.String(), req.Params.IfMatch)
}

func (s *server) ListOutboundSolvers(ctx context.Context, _ gen.ListOutboundSolversRequestObject) (gen.ListOutboundSolversResponseObject, error) {
	backend, err := s.outboundSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListOutboundSolvers(ctx)
	return gen.ListOutboundSolvers200JSONResponse(body), err
}

func (s *server) CreateOutboundSolver(ctx context.Context, req gen.CreateOutboundSolverRequestObject) (gen.CreateOutboundSolverResponseObject, error) {
	backend, err := s.outboundSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateOutboundSolver(ctx, *req.Body)
	return gen.CreateOutboundSolver201JSONResponse(body), err
}

func (s *server) UpdateOutboundSolver(ctx context.Context, req gen.UpdateOutboundSolverRequestObject) (gen.UpdateOutboundSolverResponseObject, error) {
	backend, err := s.outboundSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.UpdateOutboundSolver(ctx, req.Id.String(), req.Params.IfMatch, *req.Body)
	return gen.UpdateOutboundSolver200JSONResponse(body), err
}

func (s *server) DeleteOutboundSolver(ctx context.Context, req gen.DeleteOutboundSolverRequestObject) (gen.DeleteOutboundSolverResponseObject, error) {
	backend, err := s.outboundSettingsBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteOutboundSolver204Response{}, backend.DeleteOutboundSolver(ctx, req.Id.String(), req.Params.IfMatch)
}

func (s *server) GetIndexerOutboundAssignment(ctx context.Context, req gen.GetIndexerOutboundAssignmentRequestObject) (gen.GetIndexerOutboundAssignmentResponseObject, error) {
	backend, err := s.outboundSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetIndexerOutboundAssignment(ctx, req.Id.String())
	return gen.GetIndexerOutboundAssignment200JSONResponse(body), err
}

func (s *server) UpdateIndexerOutboundAssignment(ctx context.Context, req gen.UpdateIndexerOutboundAssignmentRequestObject) (gen.UpdateIndexerOutboundAssignmentResponseObject, error) {
	backend, err := s.outboundSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.UpdateIndexerOutboundAssignment(ctx, req.Id.String(), req.Params.IfMatch, *req.Body)
	return gen.UpdateIndexerOutboundAssignment200JSONResponse(body), err
}

func (s *server) GetNotificationOutboundAssignment(ctx context.Context, req gen.GetNotificationOutboundAssignmentRequestObject) (gen.GetNotificationOutboundAssignmentResponseObject, error) {
	backend, err := s.outboundSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetNotificationOutboundAssignment(ctx, req.Id.String())
	return gen.GetNotificationOutboundAssignment200JSONResponse(body), err
}

func (s *server) UpdateNotificationOutboundAssignment(ctx context.Context, req gen.UpdateNotificationOutboundAssignmentRequestObject) (gen.UpdateNotificationOutboundAssignmentResponseObject, error) {
	backend, err := s.outboundSettingsBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.UpdateNotificationOutboundAssignment(ctx, req.Id.String(), req.Params.IfMatch, *req.Body)
	return gen.UpdateNotificationOutboundAssignment200JSONResponse(body), err
}
