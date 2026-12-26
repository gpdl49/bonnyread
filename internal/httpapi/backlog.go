package httpapi

import (
	"context"
	"net/http"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

// BacklogBackend manages backlog rules of the search queue (05-downloads.md
// §16).
type BacklogBackend interface {
	ListBacklogRules(context.Context) (gen.BacklogRuleList, error)
	GetBacklogRule(ctx context.Context, id int64) (gen.BacklogRule, error)
	CreateBacklogRule(context.Context, gen.BacklogRuleInput) (gen.BacklogRule, error)
	ReplaceBacklogRule(ctx context.Context, id int64, ifMatch string, input gen.BacklogRuleInput) (gen.BacklogRule, error)
	DeleteBacklogRule(ctx context.Context, id int64, ifMatch string) error
	PreviewBacklogRule(ctx context.Context, input gen.BacklogRuleInput, limit int) (gen.BacklogPreview, error)
	ListSearchQueue(context.Context, gen.ListSearchQueueParams) (gen.SearchIntentPage, error)
	AcknowledgeSearchRecurrence(ctx context.Context, itemID, slot string) error
}

func (s *server) backlogBackend() (BacklogBackend, error) {
	backend, ok := s.backend.(BacklogBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend has no search queue."}
	}
	return backend, nil
}

func (s *server) ListBacklogRules(ctx context.Context, _ gen.ListBacklogRulesRequestObject) (gen.ListBacklogRulesResponseObject, error) {
	backend, err := s.backlogBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListBacklogRules(ctx)
	return gen.ListBacklogRules200JSONResponse(body), err
}

func (s *server) GetBacklogRule(ctx context.Context, req gen.GetBacklogRuleRequestObject) (gen.GetBacklogRuleResponseObject, error) {
	backend, err := s.backlogBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.GetBacklogRule(ctx, req.RuleId)
	tag := NamingETag(body.Version)
	return gen.GetBacklogRule200JSONResponse{Body: body, Headers: gen.GetBacklogRule200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) CreateBacklogRule(ctx context.Context, req gen.CreateBacklogRuleRequestObject) (gen.CreateBacklogRuleResponseObject, error) {
	backend, err := s.backlogBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.CreateBacklogRule(ctx, *req.Body)
	tag := NamingETag(body.Version)
	return gen.CreateBacklogRule201JSONResponse{Body: body, Headers: gen.CreateBacklogRule201ResponseHeaders{ETag: &tag}}, err
}

func (s *server) ReplaceBacklogRule(ctx context.Context, req gen.ReplaceBacklogRuleRequestObject) (gen.ReplaceBacklogRuleResponseObject, error) {
	backend, err := s.backlogBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ReplaceBacklogRule(ctx, req.RuleId, req.Params.IfMatch, *req.Body)
	tag := NamingETag(body.Version)
	return gen.ReplaceBacklogRule200JSONResponse{Body: body, Headers: gen.ReplaceBacklogRule200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) DeleteBacklogRule(ctx context.Context, req gen.DeleteBacklogRuleRequestObject) (gen.DeleteBacklogRuleResponseObject, error) {
	backend, err := s.backlogBackend()
	if err != nil {
		return nil, err
	}
	return gen.DeleteBacklogRule204Response{}, backend.DeleteBacklogRule(ctx, req.RuleId, req.Params.IfMatch)
}

func (s *server) PreviewBacklogRule(ctx context.Context, req gen.PreviewBacklogRuleRequestObject) (gen.PreviewBacklogRuleResponseObject, error) {
	backend, err := s.backlogBackend()
	if err != nil {
		return nil, err
	}
	limit := 100
	if req.Params.Limit != nil {
		limit = *req.Params.Limit
	}
	body, err := backend.PreviewBacklogRule(ctx, *req.Body, limit)
	return gen.PreviewBacklogRule200JSONResponse(body), err
}

func (s *server) ListSearchQueue(ctx context.Context, req gen.ListSearchQueueRequestObject) (gen.ListSearchQueueResponseObject, error) {
	backend, err := s.backlogBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListSearchQueue(ctx, req.Params)
	return gen.ListSearchQueue200JSONResponse(body), err
}

func (s *server) AcknowledgeSearchRecurrence(ctx context.Context, req gen.AcknowledgeSearchRecurrenceRequestObject) (gen.AcknowledgeSearchRecurrenceResponseObject, error) {
	backend, err := s.backlogBackend()
	if err != nil {
		return nil, err
	}
	return gen.AcknowledgeSearchRecurrence204Response{}, backend.AcknowledgeSearchRecurrence(ctx, req.Body.ItemId, req.Body.Slot)
}
