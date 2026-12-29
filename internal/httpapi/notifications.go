package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

type NotificationPost struct{ Key, Hash string }

type NotificationBackend interface {
	ListNotificationEventTypes(context.Context) (gen.NotificationEventTypeList, error)
	ListNotificationTargets(context.Context, gen.ListNotificationTargetsParams) (gen.NotificationTargetList, error)
	GetNotificationTarget(context.Context, string) (gen.NotificationTarget, error)
	CreateNotificationTarget(context.Context, gen.NotificationTargetCreate, NotificationPost) (gen.NotificationTarget, bool, error)
	UpdateNotificationTarget(context.Context, string, string, gen.NotificationTargetUpdate) (gen.NotificationTarget, error)
	DeleteNotificationTarget(context.Context, string, string) error
	ListNotificationDeliveries(context.Context, string, gen.ListNotificationDeliveriesParams) (gen.NotificationDeliveryList, error)
	TestNotificationTarget(context.Context, string, NotificationPost) (gen.NotificationDelivery, bool, error)
	ListNotificationTemplates(context.Context) (gen.NotificationTemplateCatalog, error)
	PreviewNotificationTemplate(context.Context, gen.NotificationTemplate) (gen.NotificationTemplatePreview, error)
}

func (s *server) notificationBackend() (NotificationBackend, error) {
	if s.notifications != nil {
		return s.notifications, nil
	}
	backend, ok := s.backend.(NotificationBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage notifications."}
	}
	return backend, nil
}

func notificationPost(ctx context.Context, key *gen.IdempotencyKey) NotificationPost {
	info, _ := ctx.Value(requestInfoKey).(requestInfo)
	return NotificationPost{Key: deref(key), Hash: info.hash}
}

func (s *server) ListNotificationEventTypes(ctx context.Context, _ gen.ListNotificationEventTypesRequestObject) (gen.ListNotificationEventTypesResponseObject, error) {
	backend, err := s.notificationBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListNotificationEventTypes(ctx)
	return gen.ListNotificationEventTypes200JSONResponse(body), err
}

func (s *server) ListNotificationTargets(ctx context.Context, req gen.ListNotificationTargetsRequestObject) (gen.ListNotificationTargetsResponseObject, error) {
	backend, err := s.notificationBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListNotificationTargets(ctx, req.Params)
	return gen.ListNotificationTargets200JSONResponse(body), err
}

func (s *server) CreateNotificationTarget(ctx context.Context, req gen.CreateNotificationTargetRequestObject) (gen.CreateNotificationTargetResponseObject, error) {
	backend, err := s.notificationBackend()
	if err != nil {
		return nil, err
	}
	body, replayed, err := backend.CreateNotificationTarget(ctx, *req.Body, notificationPost(ctx, req.Params.IdempotencyKey))
	if err != nil {
		return nil, err
	}
	tag := strconv.Quote(strconv.Itoa(body.Version))
	location := mountPath(ctx) + "/api/v1/notification-targets/" + body.Id.String()
	return gen.CreateNotificationTarget201JSONResponse{Body: body, Headers: gen.CreateNotificationTarget201ResponseHeaders{
		ETag: &tag, Location: &location, IdempotentReplayed: &replayed,
	}}, nil
}

func (s *server) GetNotificationTarget(ctx context.Context, req gen.GetNotificationTargetRequestObject) (gen.GetNotificationTargetResponseObject, error) {
	backend, err := s.notificationBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetNotificationTarget(ctx, req.TargetId.String())
	if err != nil {
		return nil, err
	}
	tag := strconv.Quote(strconv.Itoa(body.Version))
	for match := range strings.SplitSeq(deref(req.Params.IfNoneMatch), ",") {
		match = strings.TrimSpace(match)
		if match == "*" || strings.TrimPrefix(match, "W/") == tag {
			return gen.GetNotificationTarget304Response{Headers: gen.GetNotificationTarget304ResponseHeaders{ETag: &tag}}, nil
		}
	}
	return gen.GetNotificationTarget200JSONResponse{Body: body, Headers: gen.GetNotificationTarget200ResponseHeaders{ETag: &tag}}, nil
}

func (s *server) UpdateNotificationTarget(ctx context.Context, req gen.UpdateNotificationTargetRequestObject) (gen.UpdateNotificationTargetResponseObject, error) {
	backend, err := s.notificationBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.UpdateNotificationTarget(ctx, req.TargetId.String(), deref(req.Params.IfMatch), *req.Body)
	var precondition *NotificationPrecondition
	if errors.As(err, &precondition) {
		return notificationMismatch{ctx, precondition}, nil
	}
	tag := strconv.Quote(strconv.Itoa(body.Version))
	return gen.UpdateNotificationTarget200JSONResponse{Body: body, Headers: gen.UpdateNotificationTarget200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) DeleteNotificationTarget(ctx context.Context, req gen.DeleteNotificationTargetRequestObject) (gen.DeleteNotificationTargetResponseObject, error) {
	backend, err := s.notificationBackend()
	if err != nil {
		return nil, err
	}
	err = backend.DeleteNotificationTarget(ctx, req.TargetId.String(), deref(req.Params.IfMatch))
	var precondition *NotificationPrecondition
	if errors.As(err, &precondition) {
		return notificationMismatch{ctx, precondition}, nil
	}
	return gen.DeleteNotificationTarget204Response{}, err
}

func (s *server) ListNotificationDeliveries(ctx context.Context, req gen.ListNotificationDeliveriesRequestObject) (gen.ListNotificationDeliveriesResponseObject, error) {
	backend, err := s.notificationBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListNotificationDeliveries(ctx, req.TargetId.String(), req.Params)
	return gen.ListNotificationDeliveries200JSONResponse(body), err
}

func (s *server) TestNotificationTarget(ctx context.Context, req gen.TestNotificationTargetRequestObject) (gen.TestNotificationTargetResponseObject, error) {
	backend, err := s.notificationBackend()
	if err != nil {
		return nil, err
	}
	body, replayed, err := backend.TestNotificationTarget(ctx, req.TargetId.String(), notificationPost(ctx, req.Params.IdempotencyKey))
	return gen.TestNotificationTarget200JSONResponse{Body: body, Headers: gen.TestNotificationTarget200ResponseHeaders{IdempotentReplayed: &replayed}}, err
}

func (s *server) ListNotificationTemplates(ctx context.Context, _ gen.ListNotificationTemplatesRequestObject) (gen.ListNotificationTemplatesResponseObject, error) {
	backend, err := s.notificationBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListNotificationTemplates(ctx)
	return gen.ListNotificationTemplates200JSONResponse(body), err
}

func (s *server) PreviewNotificationTemplate(ctx context.Context, req gen.PreviewNotificationTemplateRequestObject) (gen.PreviewNotificationTemplateResponseObject, error) {
	backend, err := s.notificationBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.PreviewNotificationTemplate(ctx, *req.Body)
	return gen.PreviewNotificationTemplate200JSONResponse(body), err
}

type NotificationPrecondition struct{ ETag string }

func (*NotificationPrecondition) Error() string { return "precondition_failed" }

type notificationMismatch struct {
	ctx context.Context
	err *NotificationPrecondition
}

func (r notificationMismatch) write(w http.ResponseWriter) error {
	w.Header().Set("ETag", r.err.ETag)
	writeError(w, r.ctx, &Problem{Status: http.StatusPreconditionFailed, Code: "precondition_failed",
		Detail: "The notification connection changed. Reload it and try again."})
	return nil
}

func (r notificationMismatch) VisitUpdateNotificationTargetResponse(w http.ResponseWriter) error {
	return r.write(w)
}

func (r notificationMismatch) VisitDeleteNotificationTargetResponse(w http.ResponseWriter) error {
	return r.write(w)
}
