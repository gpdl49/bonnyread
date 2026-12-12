package httpapi

import (
	"context"
	"net/http"
	"testing"

	"github.com/gpdl49/bonnyread/internal/httpapi/gen"
)

func TestAdoptionAndPreviewRoutes(t *testing.T) {
	for _, tc := range []struct {
		method, path, body, operation string
	}{
		{http.MethodPost, "/api/v1/library/adoption/scan", "", "scanLibraryAdoption"},
		{http.MethodPost, "/api/v1/library/adoption/confirm", `{"candidateId":"candidate","title":"Example","year":2024,"slot":"1080p","metadataId":"tmdb:123"}`, "confirmLibraryAdoption"},
		{http.MethodGet, "/api/v1/settings/preview/sonarr", "", "previewSettings"},
	} {
		t.Run(tc.operation, func(t *testing.T) {
			calls := 0
			handler := handlerFor(t, &fakeBackend{execute: func(_ context.Context, call Call) (Reply, error) {
				calls++
				if call.Operation != tc.operation {
					t.Fatalf("dispatched %s, expected %s", call.Operation, tc.operation)
				}
				if tc.operation == "confirmLibraryAdoption" {
					a := call.Adoption
					if a == nil || a.CandidateId != "candidate" || a.Title != "Example" || a.Year != 2024 ||
						a.Slot != "1080p" || a.MetadataId == nil || *a.MetadataId != "tmdb:123" {
						t.Fatal("confirmation body was not passed to the backend")
					}
				}
				if tc.operation == "previewSettings" && call.SettingsSource != gen.Sonarr {
					t.Fatal("settings source was not passed to the backend")
				}
				return Reply{Status: http.StatusOK, Body: []byte("{}")}, nil
			}})

			r := request(tc.method, tc.path, tc.body)
			r.Header.Del("Cookie")
			checkProblem(t, serve(handler, r), http.StatusUnauthorized, "unauthenticated")
			if tc.method == http.MethodPost {
				r := request(tc.method, tc.path, tc.body)
				r.Header.Set("Origin", "https://another.example")
				checkProblem(t, serve(handler, r), http.StatusForbidden, "csrf_rejected")
			}
			w := serve(handler, request(tc.method, tc.path, tc.body))
			if w.Code != http.StatusOK || calls != 1 || w.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("status=%d calls=%d headers=%v body=%s", w.Code, calls, w.Header(), w.Body)
			}
		})
	}
}

func TestPreviewRejectsUnconfiguredSourceNamesAndQueryCredentials(t *testing.T) {
	h := handlerFor(t, &fakeBackend{})
	for _, tc := range []struct{ path, code string }{
		{"/api/v1/settings/preview/prowlarr", "validation_failed"},
		{"/api/v1/settings/preview/radarr?apikey=synthetic", "query_credential_rejected"},
	} {
		w := serve(h, request(http.MethodGet, tc.path, ""))
		checkProblem(t, w, http.StatusBadRequest, tc.code)
	}
}
