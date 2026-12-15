package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

type IndexerBackend interface {
	ListIndexers(context.Context, gen.ListIndexersParams) (gen.IndexerList, error)
	GetIndexer(context.Context, string) (gen.Indexer, string, error)
	CreateIndexer(context.Context, gen.IndexerCreate) (gen.Indexer, string, error)
	UpdateIndexer(context.Context, string, string, gen.IndexerUpdate) (gen.Indexer, string, error)
	DeleteIndexer(context.Context, string, string) error
	TestIndexer(context.Context, string) (gen.Indexer, string, error)
}

func (s *server) indexerBackend() (IndexerBackend, error) {
	backend, ok := s.backend.(IndexerBackend)
	if !ok {
		return nil, &Problem{Status: http.StatusNotImplemented, Code: "not_implemented", Detail: "This backend does not manage indexers."}
	}
	return backend, nil
}

func (s *server) ListIndexers(ctx context.Context, req gen.ListIndexersRequestObject) (gen.ListIndexersResponseObject, error) {
	backend, err := s.indexerBackend()
	if err != nil {
		return nil, err
	}
	body, err := backend.ListIndexers(ctx, req.Params)
	return gen.ListIndexers200JSONResponse(body), err
}

func (s *server) GetIndexer(ctx context.Context, req gen.GetIndexerRequestObject) (gen.GetIndexerResponseObject, error) {
	backend, err := s.indexerBackend()
	if err != nil {
		return nil, err
	}
	body, tag, err := backend.GetIndexer(ctx, req.IndexerId.String())
	if err != nil {
		return nil, err
	}
	for match := range strings.SplitSeq(deref(req.Params.IfNoneMatch), ",") {
		match = strings.TrimSpace(match)
		if match == "*" || strings.TrimPrefix(match, "W/") == tag {
			return gen.GetIndexer304Response{Headers: gen.GetIndexer304ResponseHeaders{ETag: &tag}}, nil
		}
	}
	return gen.GetIndexer200JSONResponse{Body: body, Headers: gen.GetIndexer200ResponseHeaders{ETag: &tag}}, nil
}

func (s *server) CreateIndexer(ctx context.Context, req gen.CreateIndexerRequestObject) (gen.CreateIndexerResponseObject, error) {
	backend, err := s.indexerBackend()
	if err != nil {
		return nil, err
	}
	body, tag, err := backend.CreateIndexer(ctx, *req.Body)
	location := mountPath(ctx) + "/api/v1/indexers/" + body.Id.String()
	return gen.CreateIndexer201JSONResponse{Body: body, Headers: gen.CreateIndexer201ResponseHeaders{ETag: &tag, Location: &location}}, err
}

func (s *server) UpdateIndexer(ctx context.Context, req gen.UpdateIndexerRequestObject) (gen.UpdateIndexerResponseObject, error) {
	backend, err := s.indexerBackend()
	if err != nil {
		return nil, err
	}
	body, tag, err := backend.UpdateIndexer(ctx, req.IndexerId.String(), deref(req.Params.IfMatch), *req.Body)
	var precondition *IndexerPrecondition
	if errors.As(err, &precondition) {
		return indexerMismatch{ctx, precondition}, nil
	}
	return gen.UpdateIndexer200JSONResponse{Body: body, Headers: gen.UpdateIndexer200ResponseHeaders{ETag: &tag}}, err
}

func (s *server) DeleteIndexer(ctx context.Context, req gen.DeleteIndexerRequestObject) (gen.DeleteIndexerResponseObject, error) {
	backend, err := s.indexerBackend()
	if err != nil {
		return nil, err
	}
	err = backend.DeleteIndexer(ctx, req.IndexerId.String(), deref(req.Params.IfMatch))
	var precondition *IndexerPrecondition
	if errors.As(err, &precondition) {
		return indexerMismatch{ctx, precondition}, nil
	}
	return gen.DeleteIndexer204Response{}, err
}

func (s *server) TestIndexer(ctx context.Context, req gen.TestIndexerRequestObject) (gen.TestIndexerResponseObject, error) {
	backend, err := s.indexerBackend()
	if err != nil {
		return nil, err
	}
	body, tag, err := backend.TestIndexer(ctx, req.IndexerId.String())
	var limited *IndexerTestLimited
	if errors.As(err, &limited) {
		return indexerTestLimitedResponse{ctx, limited.RetryAt}, nil
	}
	return gen.TestIndexer200JSONResponse{Body: body, Headers: gen.TestIndexer200ResponseHeaders{ETag: &tag}}, err
}

type IndexerPrecondition struct{ ETag string }

func (*IndexerPrecondition) Error() string { return "precondition_failed" }

type indexerMismatch struct {
	ctx context.Context
	err *IndexerPrecondition
}

func (r indexerMismatch) write(w http.ResponseWriter) error {
	w.Header().Set("ETag", r.err.ETag)
	writeError(w, r.ctx, &Problem{Status: http.StatusPreconditionFailed, Code: "precondition_failed", Detail: "The indexer changed. Reload it and try again."})
	return nil
}

func (r indexerMismatch) VisitUpdateIndexerResponse(w http.ResponseWriter) error { return r.write(w) }
func (r indexerMismatch) VisitDeleteIndexerResponse(w http.ResponseWriter) error { return r.write(w) }

type IndexerTestLimited struct{ RetryAt time.Time }

func (*IndexerTestLimited) Error() string { return "rate_limited" }

type indexerTestLimitedResponse struct {
	ctx context.Context
	at  time.Time
}

func (r indexerTestLimitedResponse) VisitTestIndexerResponse(w http.ResponseWriter) error {
	delay := max(1, int64((time.Until(r.at)+time.Second-1)/time.Second))
	w.Header().Set("Retry-After", strconv.FormatInt(delay, 10))
	writeError(w, r.ctx, &Problem{Status: http.StatusTooManyRequests, Code: "rate_limited", Detail: "The indexer request limit was reached."})
	return nil
}
