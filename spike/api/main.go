package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"strconv"
	"time"

	middleware "github.com/oapi-codegen/nethttp-middleware"
)

const heartbeat = 15 * time.Second

type server struct {
	events    *eventLog
	heartbeat time.Duration
}

var _ StrictServerInterface = (*server)(nil)

func newHandler(s *server) (http.Handler, error) {
	spec, err := GetSwagger()
	if err != nil {
		return nil, err
	}
	if err := spec.Validate(context.Background()); err != nil {
		return nil, err
	}
	badRequest := func(w http.ResponseWriter, _ *http.Request, _ error) {
		writeProblem(w, http.StatusBadRequest)
	}
	strict := NewStrictHandlerWithOptions(s, nil, StrictHTTPServerOptions{
		RequestErrorHandlerFunc: badRequest,
		ResponseErrorHandlerFunc: func(w http.ResponseWriter, _ *http.Request, err error) {
			log.Printf("strict response: %v", err)
			writeProblem(w, http.StatusInternalServerError)
		},
	})
	router := HandlerWithOptions(strict, StdHTTPServerOptions{ErrorHandlerFunc: badRequest})
	validate := middleware.OapiRequestValidatorWithOptions(spec, &middleware.Options{
		ErrorHandler: func(w http.ResponseWriter, _ string, status int) {
			writeProblem(w, status)
		},
	})
	return validate(router), nil
}

func writeProblem(w http.ResponseWriter, status int) {
	code := "validation_failed"
	if status == http.StatusInternalServerError {
		code = "internal_error"
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(Problem{
		Type:  "https://bonnyread.dev/problems/" + code,
		Title: http.StatusText(status), Status: status, Code: code,
	})
}

func (s *server) GetMeta(context.Context, GetMetaRequestObject) (GetMetaResponseObject, error) {
	return GetMeta200JSONResponse{Name: "Bonnyread API spike", ApiVersion: "0.1.0"}, nil
}

func (s *server) StartSearch(_ context.Context, req StartSearchRequestObject) (StartSearchResponseObject, error) {
	indexer := "fixture-indexer"
	if req.Body.IndexerId.IsSpecified() && !req.Body.IndexerId.IsNull() {
		value, err := req.Body.IndexerId.Get()
		if err != nil {
			return nil, err
		}
		indexer = value
	}
	id := s.events.publish(indexer)
	return StartSearch202JSONResponse{SearchId: strconv.FormatInt(id, 10)}, nil
}

func (s *server) StreamEvents(ctx context.Context, req StreamEventsRequestObject) (StreamEventsResponseObject, error) {
	return eventStream{ctx: ctx, log: s.events, cursor: req.Params.LastEventID, heartbeat: s.heartbeat}, nil
}

func main() {
	addr := flag.String("listen", "127.0.0.1:7979", "HTTP listen address")
	flag.Parse()

	handler, err := newHandler(&server{events: newEventLog(), heartbeat: heartbeat})
	if err != nil {
		log.Fatal(err)
	}
	httpServer := &http.Server{Addr: *addr, Handler: handler, ReadHeaderTimeout: 5 * time.Second}
	log.Printf("API spike listening on %s", *addr)
	log.Fatal(httpServer.ListenAndServe())
}
