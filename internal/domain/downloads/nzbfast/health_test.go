package nzbfast

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/gpdl49/bonnyread/internal/platform/health"
)

// fakeNZBFast answers the version and settings requests the real client sends.
func fakeNZBFast(t *testing.T, status int, version string) *Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("apikey") != "fake-key" && r.Header.Get("X-Api-Key") != "fake-key" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Query().Get("mode") {
		case "version":
			_ = json.NewEncoder(w).Encode(map[string]string{"nzbfast": version})
		case "get_config":
			_ = json.NewEncoder(w).Encode(map[string]any{"config": map[string]any{"nzbfast": map[string]any{"auto_rename": true}}})
		default:
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	client, err := New(server.URL, "fake-key")
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestDownloadClientCheck(t *testing.T) {
	check := func(client *Client) health.DownloadClientCheck {
		return health.DownloadClientCheck{Name: "nzbfast", Probe: client.CheckVersion,
			Settings: func(ctx context.Context) error { return client.Verify(ctx, t.TempDir()) }}
	}
	if got := codes(run(t, check(fakeNZBFast(t, http.StatusServiceUnavailable, "")))); !slices.Equal(got, []string{health.CodeClientUnreachable + "@nzbfast"}) {
		t.Fatalf("unavailable: %v", got)
	}
	if got := codes(run(t, check(fakeNZBFast(t, http.StatusOK, "0.0.1")))); !slices.Equal(got, []string{health.CodeClientUnreachable + "@nzbfast"}) {
		t.Fatalf("unqualified version: %v", got)
	}
	got := run(t, check(fakeNZBFast(t, http.StatusOK, Version)))
	if !slices.Equal(codes(got), []string{health.CodeClientSettings + "@nzbfast"}) {
		t.Fatalf("settings drift: %v", codes(got))
	}
	if len(got[0].Args) != 1 || got[0].Args["client"] != "nzbfast" {
		t.Fatalf("args must not carry error text: %v", got[0].Args)
	}
	stopped := httptest.NewServer(http.NotFoundHandler())
	stopped.Close()
	client, err := New(stopped.URL, "fake-key")
	if err != nil {
		t.Fatal(err)
	}
	if got := codes(run(t, check(client))); !slices.Equal(got, []string{health.CodeClientUnreachable + "@nzbfast"}) {
		t.Fatalf("refused connection: %v", got)
	}
	slow := health.DownloadClientCheck{Name: "nzbfast", Probe: func(ctx context.Context) error {
		deadline, ok := ctx.Deadline()
		if !ok || time.Until(deadline) > 20*time.Second {
			t.Errorf("probe has no bounded deadline")
		}
		return context.DeadlineExceeded
	}}
	if got := codes(run(t, slow)); !slices.Equal(got, []string{health.CodeClientUnreachable + "@nzbfast"}) {
		t.Fatalf("slow client: %v", got)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := slow.Run(cancelled); err == nil {
		t.Fatal("cancelled run recorded an issue instead of returning the cancellation")
	}
	ok := health.DownloadClientCheck{Name: "nzbfast", Probe: func(context.Context) error { return nil }, Settings: func(context.Context) error { return nil }}
	if got := run(t, ok); len(got) != 0 {
		t.Fatalf("healthy client: %v", codes(got))
	}
}

func codes(issues []health.Issue) []string {
	out := make([]string, len(issues))
	for i, issue := range issues {
		out[i] = issue.Code + "@" + issue.Subject
	}
	return out
}

func run(t *testing.T, check health.Check) []health.Issue {
	t.Helper()
	issues, err := check.Run(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return issues
}
