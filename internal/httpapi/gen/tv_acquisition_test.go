package gen

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3filter"
	"github.com/getkin/kin-openapi/routers/legacy"
)

func TestTVAcquisitionContract(t *testing.T) {
	const searchID = "0190d3c0-0000-7000-8000-000000000001"
	const downloadID = "0190d3c0-0000-7000-8000-000000000002"
	const createPath = "/api/v1/tv/series/12/episodes/34/searches"
	const resultsPath = "/api/v1/tv/searches/" + searchID + "/results"
	const grabPath = resultsPath + "/managed:indexer:row/grab"
	const downloadsPath = "/api/v1/tv/downloads"
	const packStatusPath = "/api/v1/tv/pack-reservations"
	const retryPackPath = packStatusPath + "/" + downloadID + "/retry"
	const retryPath = downloadsPath + "/" + downloadID + "/retry-import"
	const packGrabPath = "/api/v1/tv/season-searches/77/candidates/managed:indexer:row/grab"

	spec, err := GetSwagger()
	if err != nil {
		t.Fatal(err)
	}
	router, err := legacy.NewRouter(spec)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		method, path, operation, permission string
		status                              int
		body                                string
	}{
		{http.MethodPost, createPath, "createTVEpisodeSearch", "library:execute:search", 202,
			`{"searchId":"` + searchID + `"}`},
		{http.MethodGet, resultsPath + "?limit=2&cursor=next&indexerId=indexer", "listTVSearchResults", "library:execute:search", 200,
			`{"items":[{"id":"managed:indexer:row","title":"Signal.S01E01","accepted":true,"reasons":[],"slot":"hd","protocol":"usenet"}],"nextCursor":"more","state":"succeeded"}`},
		{http.MethodPost, grabPath, "grabTVRelease", "library:execute:grab", 202,
			`{"id":"42","type":"tv_grab","state":"queued","createdAt":"2026-01-01T00:00:00Z","createdBy":"owner","target":{"type":"tv_download","id":"` + downloadID + `"},"progress":{},"startedAt":null,"finishedAt":null}`},
		{http.MethodGet, downloadsPath + "?limit=2&cursor=next", "listTVDownloads", "activity:read", 200,
			`{"items":[{"id":"` + downloadID + `","seriesId":"12","episodeId":"34","releaseTitle":"Signal.S01E01","phase":"downloading","detail":"client_tracking","version":2}],"nextCursor":null}`},
		{http.MethodGet, packStatusPath + "?limit=2&cursor=next", "listTVPackReservations", "activity:read", 200,
			`{"items":[{"id":"` + downloadID + `","createdAt":"2026-01-01T00:00:00Z","titleSlotId":"12","seasonId":"34","rootFolderId":"tv","fullSeason":true,"phase":"duplicate_held","version":2,"heldClaims":[{"itemSlotId":"56","episode":1,"gain":false}],"recoveryReason":"external_or_unresolved_original"}],"nextCursor":null}`},
		{http.MethodPost, packGrabPath, "grabTVSeasonPack", "library:execute:grab", 202,
			`{"id":"` + downloadID + `","createdAt":"2026-01-01T00:00:00Z","titleSlotId":"12","seasonId":"34","rootFolderId":"tv","fullSeason":true,"phase":"prepared","version":1,"heldClaims":[{"itemSlotId":"56","episode":2,"gain":true}]}`},
		{http.MethodPost, retryPackPath, "retryTVPackReservation", "library:execute:import", 202,
			`{"reservationId":"` + downloadID + `","version":4}`},
		{http.MethodPost, retryPath, "retryTVImport", "library:execute:import", 202,
			`{"id":"43","type":"tv_import","state":"queued","createdAt":"2026-01-01T00:00:00Z","createdBy":"owner","target":{"type":"tv_download","id":"` + downloadID + `"},"progress":{},"startedAt":null,"finishedAt":null}`},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			hasBody := tc.path == retryPath || tc.path == retryPackPath
			if hasBody {
				r = httptest.NewRequest(tc.method, tc.path, strings.NewReader(`{"version":3}`))
				r.Header.Set("Content-Type", "application/json")
			}
			route, params, err := router.FindRoute(r)
			if err != nil {
				t.Fatal(err)
			}
			op := route.Operation
			if op.OperationID != tc.operation || op.Extensions["x-permission"] != tc.permission ||
				!reflect.DeepEqual(op.Extensions["x-scope"], map[string]any{"kind": "tv"}) {
				t.Fatalf("unexpected operation or scope: %s %+v", op.OperationID, op.Extensions)
			}
			if tc.method == http.MethodPost {
				if op.Extensions["x-idempotent-required"] != true || (op.RequestBody != nil) != hasBody ||
					op.Responses.Status(409) == nil || op.Responses.Status(422) == nil {
					t.Fatal("expected an idempotent write, with a body only for a retry, with conflict and invalid-action responses")
				}
				r.Header.Set("Idempotency-Key", "tv-contract")
			}
			input := &openapi3filter.RequestValidationInput{
				Request: r, PathParams: params, Route: route,
				Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc},
			}
			if err := openapi3filter.ValidateRequest(t.Context(), input); err != nil {
				t.Fatal(err)
			}
			response := &openapi3filter.ResponseValidationInput{
				RequestValidationInput: input, Status: tc.status, Header: http.Header{"Content-Type": {"application/json"}},
			}
			if tc.method == http.MethodPost {
				response.Header.Set("Idempotent-Replayed", "false")
			}
			if tc.path == grabPath || tc.path == retryPath {
				response.Header.Set("Location", "/api/v1/jobs/42")
			}
			if err := openapi3filter.ValidateResponse(t.Context(), response.SetBodyBytes([]byte(tc.body))); err != nil {
				t.Fatal(err)
			}
		})
	}

	for _, tc := range []struct {
		name, method, path, key string
	}{
		{"search missing key", http.MethodPost, createPath, ""},
		{"grab missing key", http.MethodPost, grabPath, ""},
		{"invalid series ID", http.MethodPost, "/api/v1/tv/series/012/episodes/34/searches", "key"},
		{"invalid episode ID", http.MethodPost, "/api/v1/tv/series/12/episodes/0/searches", "key"},
		{"invalid results limit", http.MethodGet, resultsPath + "?limit=0", ""},
		{"empty download cursor", http.MethodGet, downloadsPath + "?cursor=", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(tc.method, tc.path, nil)
			if tc.key != "" {
				r.Header.Set("Idempotency-Key", tc.key)
			}
			route, params, err := router.FindRoute(r)
			if err != nil {
				t.Fatal(err)
			}
			if err := openapi3filter.ValidateRequest(t.Context(), &openapi3filter.RequestValidationInput{
				Request: r, PathParams: params, Route: route,
				Options: &openapi3filter.Options{AuthenticationFunc: openapi3filter.NoopAuthenticationFunc},
			}); err == nil {
				t.Fatal("expected request validation to fail")
			}
		})
	}
}

func TestTVAcquisitionBindingRejectsInvalidSearchID(t *testing.T) {
	handler := Handler(NewStrictHandler(nil, nil))
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/tv/searches/invalid/results"},
		{http.MethodPost, "/api/v1/tv/searches/invalid/results/managed:indexer:row/grab"},
	} {
		r := httptest.NewRequest(tc.method, tc.path, nil)
		r.Header.Set("Idempotency-Key", "tv-contract")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		if w.Code != http.StatusBadRequest {
			t.Errorf("%s %s returned %d, want 400", tc.method, tc.path, w.Code)
		}
	}
}
