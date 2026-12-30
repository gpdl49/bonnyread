package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gpdl49/bonnyread/internal/api/gen"
	"github.com/gpdl49/bonnyread/internal/platform/logging"
)

type extendedProblem struct{ *Problem }

func (e extendedProblem) Unwrap() error { return e.Problem }
func (e extendedProblem) ProblemBody(instance string) any {
	return map[string]any{"code": e.Code, "instance": instance, "requestIds": []string{"4"}}
}

func TestRequestProblemCodes(t *testing.T) {
	ctx := logging.WithRequestID(t.Context(), "req-1")
	write := func(err error) (*httptest.ResponseRecorder, string) {
		w := httptest.NewRecorder()
		writeError(w, ctx, err)
		return w, w.Body.String()
	}
	check := func(w *httptest.ResponseRecorder, status int, code gen.ProblemCode) {
		t.Helper()
		var body gen.Problem
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || w.Code != status || body.Status != status || body.Code != code || body.Instance != "req-1" {
			t.Fatalf("got %d %s (%v), want %d %s", w.Code, w.Body, err, status, code)
		}
	}
	for code, status := range map[gen.ProblemCode]int{gen.RequestOverlap: 409, gen.QuotaExceeded: 403, gen.SlotNotRequestable: 403} {
		problem := &Problem{Status: status, Code: string(code), Detail: "detail"}
		for _, err := range []error{problem, &PermissionDenied{Problem: problem, Permission: "request:create"}} {
			w, _ := write(err)
			check(w, status, code)
		}
	}
	w, body := write(extendedProblem{&Problem{Status: http.StatusConflict, Code: "request_overlap"}})
	if w.Code != http.StatusConflict || w.Header().Get("Content-Type") != "application/problem+json" ||
		body != `{"code":"request_overlap","instance":"req-1","requestIds":["4"]}`+"\n" {
		t.Fatalf("extended problem: %d %s", w.Code, body)
	}
	// An unregistered code never reaches the client, extended or not.
	w, _ = write(errors.Join(extendedProblem{&Problem{Status: 409, Code: "unregistered"}}))
	check(w, http.StatusInternalServerError, gen.InternalError)
}
