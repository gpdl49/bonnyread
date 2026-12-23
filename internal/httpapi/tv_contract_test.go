package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

func TestAddTVSeriesManualSelectionProblem(t *testing.T) {
	h := handlerFor(t, &fakeBackend{execute: func(_ context.Context, call Call) (Reply, error) {
		if call.Operation != "addTVSeries" || call.MetadataID != "tmdb:17" {
			t.Fatalf("unexpected call %+v", call)
		}
		return Reply{}, &Problem{
			Status: http.StatusConflict, Code: "metadata_selection_required", Detail: "Choose a TVDB series.",
			Candidates: []gen.TVMetadataCandidate{{MetadataId: "tvdb:23", Title: "A series"}},
		}
	}})
	w := serve(h, request(http.MethodPost, "/api/v1/tv/series", `{"metadataId":"tmdb:17"}`))
	checkProblem(t, w, http.StatusConflict, "metadata_selection_required")
	var problem gen.Problem
	if err := json.Unmarshal(w.Body.Bytes(), &problem); err != nil {
		t.Fatal(err)
	}
	if problem.Candidates == nil || len(*problem.Candidates) != 1 || (*problem.Candidates)[0].MetadataId != "tvdb:23" {
		t.Fatalf("unexpected TV candidates in %s", w.Body)
	}
}

func TestTVMonitoringContractDispatch(t *testing.T) {
	for _, tc := range []struct {
		method, path, body, operation string
		seriesID, episodeID, cursor   string
		seriesType                    string
		limit                         int
		monitored                     bool
		response                      json.RawMessage
	}{
		{method: http.MethodGet, path: "/api/v1/tv/series/12", operation: "getTVSeriesDetails", seriesID: "12",
			response: json.RawMessage(`{"series":{"id":"12","title":"Signal","metadataId":"tvdb:123"},"seasons":[],"monitoringConfigured":false}`)},
		{method: http.MethodPost, path: "/api/v1/tv/series/12/refresh", operation: "refreshTVSeries", seriesID: "12",
			response: json.RawMessage(`{"series":{"id":"12","title":"Signal","metadataId":"tvdb:123"},"seasons":[],"monitoringConfigured":false}`)},
		{method: http.MethodPut, path: "/api/v1/tv/series/12/series-type", body: `{"seriesType":"daily"}`,
			operation: "setTVSeriesType", seriesID: "12", seriesType: "daily",
			response: json.RawMessage(`{"series":{"id":"12","title":"Signal","metadataId":"tvdb:123"},"seasons":[],"monitoringConfigured":false,"seriesType":{"selected":"daily","suggested":"daily","suggestionOrigin":"daily_heuristic"}}`)},
		{method: http.MethodPut, path: "/api/v1/tv/series/12/series-type", body: `{"seriesType":"standard"}`,
			operation: "setTVSeriesType", seriesID: "12", seriesType: "standard",
			response: json.RawMessage(`{"series":{"id":"12","title":"Signal","metadataId":"tvdb:123"},"seasons":[],"monitoringConfigured":false,"seriesType":{"selected":"standard","suggested":"standard"}}`)},
		{method: http.MethodPut, path: "/api/v1/tv/series/12/episodes/34/monitoring", body: `{"monitored":true}`,
			operation: "setTVEpisodeMonitoring", seriesID: "12", episodeID: "34", monitored: true,
			response: json.RawMessage(`{"id":"34","title":"Pilot","number":1,"monitored":true,"wanted":true}`)},
		{method: http.MethodPut, path: "/api/v1/tv/series/12/episodes/34/monitoring", body: `{"monitored":false}`,
			operation: "setTVEpisodeMonitoring", seriesID: "12", episodeID: "34",
			response: json.RawMessage(`{"id":"34","title":"Pilot","number":1,"monitored":false,"wanted":false}`)},
		{method: http.MethodGet, path: "/api/v1/tv/wanted?limit=2&cursor=example", operation: "listTVWanted", limit: 2, cursor: "example",
			response: json.RawMessage(`{"items":[],"nextCursor":null}`)},
	} {
		t.Run(tc.operation+tc.body, func(t *testing.T) {
			h := handlerFor(t, &fakeBackend{execute: func(_ context.Context, call Call) (Reply, error) {
				if call.Operation != tc.operation || call.SeriesID != tc.seriesID || call.EpisodeID != tc.episodeID ||
					call.Monitored != tc.monitored || call.SeriesType != tc.seriesType || call.Cursor != tc.cursor || call.Limit != tc.limit {
					t.Fatalf("unexpected call %+v", call)
				}
				return Reply{Status: http.StatusOK, Body: tc.response}, nil
			}})
			r := request(tc.method, tc.path, tc.body)
			if tc.method == http.MethodPut {
				r.Header.Set("Origin", testOrigin)
				r.Header.Set("Content-Type", "application/json")
			}
			w := serve(h, r)
			if w.Code != http.StatusOK || w.Header().Get("Content-Type") != "application/json" || w.Body.String() != string(tc.response) {
				t.Fatalf("unexpected response %d %s", w.Code, w.Body)
			}
		})
	}
}

func TestTVMonitoringContractValidation(t *testing.T) {
	h := handlerFor(t, &fakeBackend{execute: func(context.Context, Call) (Reply, error) {
		t.Fatal("invalid TV request reached the backend")
		return Reply{}, nil
	}})
	for _, path := range []string{
		"/api/v1/tv/series/012",
		"/api/v1/tv/series/0",
		"/api/v1/tv/series/12345678901234567890",
		"/api/v1/tv/wanted?limit=0",
	} {
		checkProblem(t, serve(h, request(http.MethodGet, path, "")), http.StatusBadRequest, "validation_failed")
	}
	for _, tc := range []struct{ path, body string }{
		{"/api/v1/tv/series/12/episodes/034/monitoring", `{"monitored":true}`},
		{"/api/v1/tv/series/12/episodes/34/monitoring", `{}`},
		{"/api/v1/tv/series/12/episodes/34/monitoring", `{"monitored":"false"}`},
		{"/api/v1/tv/series/12/series-type", `{}`},
		{"/api/v1/tv/series/12/series-type", `{"seriesType":"anime"}`},
		{"/api/v1/tv/series/12/series-type", `{"seriesType":"daily","extra":true}`},
		{"/api/v1/tv/series/012/series-type", `{"seriesType":"daily"}`},
	} {
		r := request(http.MethodPut, tc.path, tc.body)
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/json")
		checkProblem(t, serve(h, r), http.StatusBadRequest, "validation_failed")
	}
}

func TestTVImportRetryContract(t *testing.T) {
	const id = "0190d3c0-0000-7000-8000-000000000002"
	post := func(h http.Handler, id, body, key string) *httptest.ResponseRecorder {
		r := request(http.MethodPost, "/api/v1/tv/downloads/"+id+"/retry-import", body)
		r.Header.Set("Origin", testOrigin)
		r.Header.Set("Content-Type", "application/json")
		if key != "" {
			r.Header.Set("Idempotency-Key", key)
		}
		return serve(h, r)
	}
	var hashes []string
	h := handlerFor(t, &fakeBackend{execute: func(_ context.Context, call Call) (Reply, error) {
		if call.Operation != "retryTVImport" || call.DownloadID != id || call.IdempotencyKey != "retry" || call.Version != int64(len(hashes)+1) {
			t.Fatalf("unexpected call %+v", call)
		}
		hashes = append(hashes, call.RequestHash)
		return Reply{Status: http.StatusAccepted, Body: json.RawMessage(`{}`), Location: "/api/v1/jobs/7"}, nil
	}})
	for _, body := range []string{`{"version":1}`, `{"version":2}`} {
		if w := post(h, id, body, "retry"); w.Code != http.StatusAccepted || w.Header().Get("Location") == "" || w.Header().Get("Idempotent-Replayed") != "false" {
			t.Fatalf("unexpected response %d %v", w.Code, w.Header())
		}
	}
	if hashes[0] == hashes[1] {
		t.Error("the idempotency hash ignores the version")
	}
	invalid := handlerFor(t, &fakeBackend{execute: func(context.Context, Call) (Reply, error) {
		t.Error("an invalid retry reached the backend")
		return Reply{}, nil
	}})
	for _, tc := range []struct{ id, body, key string }{
		{id, `{"version":1}`, ""}, {id, `{}`, "retry"}, {id, `{"version":0}`, "retry"},
		{id, `{"version":"1"}`, "retry"}, {id, `{"version":1,"force":true}`, "retry"}, {"invalid", `{"version":1}`, "retry"},
	} {
		checkProblem(t, post(invalid, tc.id, tc.body, tc.key), http.StatusBadRequest, "validation_failed")
	}
}
