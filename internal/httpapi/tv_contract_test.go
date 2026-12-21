package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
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
