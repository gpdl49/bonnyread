package api

import (
	"net/http"
	"time"

	"github.com/getkin/kin-openapi/routers"

	"github.com/gpdl49/bonnyread/internal/platform/metrics"
)

// observe records the request under its OpenAPI route template, never the
// raw path, so the label set stays bounded (PLT-096, PLT-098). Event streams
// record their full connection time.
func observe(recorder *statusRecorder, r *http.Request, route *routers.Route, started time.Time) {
	status := recorder.status
	if status == 0 {
		status = http.StatusOK
	}
	metrics.Default.ObserveHTTP(route.Path, r.Method, status, time.Since(started))
}

// statusRecorder keeps the response status. Unwrap exposes the underlying
// writer to http.ResponseController, which the event stream uses to flush.
type statusRecorder struct {
	http.ResponseWriter
	status int
}

func (recorder *statusRecorder) WriteHeader(status int) {
	if recorder.status == 0 {
		recorder.status = status
	}
	recorder.ResponseWriter.WriteHeader(status)
}

func (recorder *statusRecorder) Write(p []byte) (int, error) {
	if recorder.status == 0 {
		recorder.status = http.StatusOK
	}
	return recorder.ResponseWriter.Write(p)
}

func (recorder *statusRecorder) Unwrap() http.ResponseWriter { return recorder.ResponseWriter }
