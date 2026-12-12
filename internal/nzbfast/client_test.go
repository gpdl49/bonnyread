package nzbfast

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"
)

func TestRecoveryFixtures(t *testing.T) {
	wire, err := os.ReadFile("../../testdata/first-live/recovery.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Marker    string
		Responses map[string]json.RawMessage
		Checks    []struct {
			ID               string
			Add              string
			Queue            string
			HistoryRow       *Row
			Phase            string
			RetainedClientID string
			HeldClientID     string
			ImportAllowed    *bool
		}
	}
	if err := json.Unmarshal(wire, &fixture); err != nil {
		t.Fatal(err)
	}
	for _, check := range fixture.Checks {
		t.Run(check.ID, func(t *testing.T) {
			var queue []Row
			if check.Queue != "" {
				var result struct{ Queue struct{ Slots []Row } }
				if err := json.Unmarshal(fixture.Responses[check.Queue], &result); err != nil {
					t.Fatal(err)
				}
				queue = result.Queue.Slots
				for i := range queue {
					queue[i].Name = queue[i].Filename
				}
			}
			var knownID string
			if check.Add == "addAccepted" || check.Add == "addHeld" {
				var parsed struct {
					IDs []string `json:"nzo_ids"`
				}
				if err := json.Unmarshal(fixture.Responses[check.Add], &parsed); err != nil {
					t.Fatal(err)
				}
				knownID = parsed.IDs[0]
			}
			var history []Row
			if check.HistoryRow != nil {
				history = append(history, *check.HistoryRow)
			}
			result := Reconcile(fixture.Marker, knownID, queue, history)
			if check.Phase != "" && check.Phase != result.Phase {
				t.Errorf("phase = %s, want %s", result.Phase, check.Phase)
			}
			if check.RetainedClientID != "" && check.RetainedClientID != result.ClientID {
				t.Errorf("client ID = %s, want %s", result.ClientID, check.RetainedClientID)
			}
			if check.HeldClientID != "" && check.HeldClientID != result.HeldID {
				t.Errorf("held ID = %s, want %s", result.HeldID, check.HeldClientID)
			}
			if check.ImportAllowed != nil {
				// The adapter returns the report verbatim. The placement guard
				// independently validates this path before any filesystem use.
				expected := "/fixture/downloads/" + Category + "/" + fixture.Marker
				eligible := result.Phase == "importing" && result.Storage == expected
				if eligible != *check.ImportAllowed {
					t.Errorf("eligibility = %t, want %t (%+v)", eligible, *check.ImportAllowed, result)
				}
			}
		})
	}
}

func TestAddLostReplyThenObserve(t *testing.T) {
	const marker = "018f29b0-7a50-7afe-aada-7a1bee152001"
	var adds atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "fixture-key" || r.URL.Query().Has("apikey") {
			t.Error("incorrect client authentication")
		}
		switch r.URL.Query().Get("mode") {
		case "addfile":
			adds.Add(1)
			if r.Method != http.MethodPost || r.URL.Query().Get("nzbname") != marker || r.URL.Query().Get("cat") != Category {
				t.Errorf("incorrect add request: %s %s", r.Method, r.URL.Path)
			}
			file, header, err := r.FormFile("nzbfile")
			if err != nil {
				t.Error(err)
				return
			}
			defer file.Close()
			if header.Filename != marker+".nzb" {
				t.Error("NZB filename did not carry the exact marker")
			}
			conn, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			conn.Close()
		case "queue":
			_, _ = w.Write([]byte(`{"queue":{"slots":[{"nzo_id":"NZB-a","name":"` + marker + `","status":"Downloading"}],"noofslots":1,"noofslots_total":1}}`))
		case "history":
			_, _ = w.Write([]byte(`{"history":{"slots":[],"noofslots":0}}`))
		default:
			t.Error("unexpected observation request")
		}
	}))
	defer server.Close()
	client, err := New(server.URL, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if _, err := client.Add(ctx, marker, []byte("<nzb/>")); !errors.Is(err, ErrUncertain) {
		t.Fatalf("lost response returned %v", err)
	}
	result, err := client.Observe(ctx, marker, "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Phase != "downloading" || result.ClientID != "NZB-a" || adds.Load() != 1 {
		t.Fatalf("incorrect reconciliation: %+v, %d adds", result, adds.Load())
	}
}

func TestIncompleteQueueDoesNotAuthorizeObservation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"queue":{"slots":[],"noofslots":1,"noofslots_total":1}}`))
	}))
	defer server.Close()
	client, err := New(server.URL, "fixture-key")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Observe(context.Background(), "018f29b0-7a50-7afe-aada-7a1bee152001", "NZB-1"); err == nil {
		t.Fatal("partial queue was accepted")
	}
}
