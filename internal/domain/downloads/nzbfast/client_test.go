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
	wire, err := os.ReadFile("../../../../testdata/first-live/recovery.json")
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
	for _, category := range []string{MovieCategory, TVCategory} {
		t.Run(category, func(t *testing.T) {
			testAddLostReplyThenObserve(t, category)
		})
	}
}

func testAddLostReplyThenObserve(t *testing.T, category string) {
	const marker = "018f29b0-7a50-7afe-aada-7a1bee152001"
	var adds atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Api-Key") != "fixture-key" || r.URL.Query().Has("apikey") {
			t.Error("incorrect client authentication")
		}
		switch r.URL.Query().Get("mode") {
		case "version":
			_, _ = w.Write([]byte(`{"nzbfast":"` + Version + `"}`))
		case "addfile":
			adds.Add(1)
			query := r.URL.Query()
			if r.Method != http.MethodPost || query.Get("nzbname") != marker || query.Get("cat") != category ||
				query.Get("priority") != "0" || query.Get("pp") != "3" || query.Get("script") != "None" {
				t.Errorf("incorrect add request: %s %s", r.Method, r.URL.RequestURI())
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
			if r.URL.Query().Has("cat") {
				t.Error("queue lookup must span categories")
			}
			// The category may change after the add. Keep the original marker.
			_, _ = w.Write([]byte(`{"queue":{"slots":[{"nzo_id":"NZB-a","filename":"` + marker + `","status":"Downloading","cat":"manual"}],"noofslots":1,"noofslots_total":1}}`))
		case "history":
			if r.URL.Query().Has("cat") || r.URL.Query().Get("search") != marker {
				t.Error("history lookup must search for the marker across categories")
			}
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
	// Warm the keep-alive connection before dropping a reply to the add.
	if err := client.CheckVersion(ctx); err != nil {
		t.Fatal(err)
	}
	var addErr error
	if category == MovieCategory {
		_, addErr = client.Add(ctx, marker, []byte("<nzb/>"))
	} else {
		_, addErr = client.AddForCategory(ctx, category, marker, []byte("<nzb/>"))
	}
	if !errors.Is(addErr, ErrUncertain) {
		t.Fatalf("lost response returned %v", addErr)
	}
	result, err := client.Observe(ctx, marker, "")
	if err != nil {
		t.Fatal(err)
	}
	if result.Phase != "downloading" || result.ClientID != "NZB-a" || adds.Load() != 1 {
		t.Fatalf("incorrect reconciliation: %+v, %d adds", result, adds.Load())
	}
}

func TestUnsupportedCategoryRejectedLocally(t *testing.T) {
	client := &Client{} // No endpoint or HTTP transport.
	ctx := context.Background()
	const marker = "018f29b0-7a50-7afe-aada-7a1bee152001"
	for _, category := range []string{"", "other"} {
		if _, err := client.AddForCategory(ctx, category, marker, []byte("<nzb/>")); !errors.Is(err, ErrRejected) {
			t.Errorf("add with category %q returned %v", category, err)
		}
		if err := client.VerifyForCategory(ctx, category, "/fixture/downloads"); err == nil {
			t.Errorf("verified unsupported category %q", category)
		}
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

// The source for these synthetic wire rows is NZBFast v1.11.0:
// api/sabcompat.rs (password_needed, has_password), daemon/history.rs
// (password_required, fail_action), and daemon/job.rs (finalize_completed_gen).
func TestNZBFastClassification(t *testing.T) {
	const marker = "018f29b0-7a50-7afe-aada-7a1bee152001"
	const absentQueue = `{"queue":{"slots":[],"noofslots":0,"noofslots_total":0}}`
	const absentHistory = `{"history":{"slots":[],"noofslots":0}}`
	const queuePasswordHint = `{"queue":{"slots":[{"nzo_id":"nzo-a","filename":"` + marker + `","status":"Downloading","password_needed":true}],"noofslots":1,"noofslots_total":1}}`
	for _, tt := range []struct {
		name, queue, historyRow, addBody, phase, detail string
		status                                          int
		addError                                        error
	}{
		{name: "queue password hint is provisional", queue: queuePasswordHint, phase: "downloading", detail: "queue_observed"},
		{name: "history locked after extraction", historyRow: `"status":"Failed","password_required":true,"fail_action":"password","auto_retry_at":null`, phase: "failed", detail: DetailEncrypted},
		{name: "older parked lock", historyRow: `"status":"Completed","password_required":true`, phase: "failed", detail: DetailEncrypted},
		{name: "typed password action", historyRow: `"status":"Failed","fail_action":"password"`, phase: "failed", detail: DetailEncrypted},
		{name: "generic unpack block", historyRow: `"status":"Completed","has_password":true,"password_required":false,"unpack_blocked_by":"part1.rar","fail_message":"password required to unpack"`, phase: "import_blocked", detail: "unpack_blocked"},
		{name: "unpack failure", historyRow: `"status":"Failed","fail_kind":"local","fail_action":"path","password_required":false`, phase: "failed", detail: "native_failed"},
		{name: "native retry pending", historyRow: `"status":"Failed","auto_retry_at":1234,"fail_action":"retry"`, phase: "downloading", detail: "native_retry_pending"},
		{name: "missing item", phase: "submission_unknown", detail: "marker_absent"},
		{name: "service unavailable with a queue password hint", queue: queuePasswordHint, status: http.StatusServiceUnavailable},
		{name: "gateway not found", status: http.StatusNotFound},
		{name: "unauthorised", status: http.StatusUnauthorized, addError: ErrUncertain},
		{name: "rejected add", addBody: `{"status":false}`, addError: ErrRejected},
		{name: "unknown add", addBody: `{"status":true}`, addError: ErrUncertain},
	} {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mode := r.URL.Query().Get("mode")
				if tt.status != 0 && mode != "queue" {
					w.WriteHeader(tt.status)
					return
				}
				switch mode {
				case "addfile":
					_, _ = w.Write([]byte(tt.addBody))
				case "queue":
					body := tt.queue
					if body == "" {
						body = absentQueue
					}
					_, _ = w.Write([]byte(body))
				case "history":
					body := absentHistory
					if tt.historyRow != "" {
						body = `{"history":{"slots":[{"nzo_id":"nzo-a","name":"` + marker + `",` + tt.historyRow + `}],"noofslots":1}}`
					}
					_, _ = w.Write([]byte(body))
				}
			}))
			t.Cleanup(server.Close)
			client, err := New(server.URL, "fixture")
			if err != nil {
				t.Fatal(err)
			}
			if tt.addError != nil {
				if _, err := client.Add(t.Context(), marker, []byte("<nzb/>")); !errors.Is(err, tt.addError) {
					t.Fatalf("add error = %v, want %v", err, tt.addError)
				}
				return
			}
			got, err := client.Observe(t.Context(), marker, "")
			if (err != nil) != (tt.status != 0) || got.Phase != tt.phase || got.Detail != tt.detail {
				t.Fatalf("observation = %+v, %v, want %s/%s", got, err, tt.phase, tt.detail)
			}
		})
	}
}
