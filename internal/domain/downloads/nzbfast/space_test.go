package nzbfast

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestNZBFastReportedSpace(t *testing.T) {
	for _, c := range []struct {
		name, status string
		want         int64
		unknown      bool
	}{
		{"decimal GB", `{"status":{"diskspace1":"12.34","diskspace2":"20.00"}}`, 12340000000, false},
		{"zero", `{"status":{"diskspace1":"0.00"}}`, 0, false},
		{"fallback", `{"status":{"diskspace1":"NaN","diskspace2":1.25}}`, 1250000000, false},
		{"unknown", `{"status":{"diskspace1":[],"diskspace2":"unknown"}}`, 0, true},
		{"absent", `{"status":{}}`, 0, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			service := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("mode") != "status" || r.Header.Get("X-Api-Key") != "synthetic-key" {
					t.Error("unexpected NZBFast status request")
				}
				fmt.Fprint(w, c.status)
			}))
			defer service.Close()
			client, err := New(service.URL, "synthetic-key")
			if err != nil {
				t.Fatal(err)
			}
			got, err := client.AvailableBytes(t.Context())
			if err != nil || c.unknown != (got == nil) || got != nil && *got != c.want {
				t.Fatalf("space %v, err=%v, want bytes=%d unknown=%v", got, err, c.want, c.unknown)
			}
		})
	}
}
