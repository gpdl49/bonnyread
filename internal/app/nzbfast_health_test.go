package app

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/downloads/nzbfast"
	"github.com/gpdl49/bonnyread/internal/platform/health"
)

func TestNZBFastUntestedVersionHealth(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"nzbfast":"99999.0.0"}`))
	}))
	defer server.Close()
	client, err := nzbfast.New(server.URL, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name     string
		settings error
		want     []string
	}{
		{name: "safe", want: []string{"downloads.client_version_untested"}},
		{name: "drift", settings: errors.New("settings drift"), want: []string{
			health.CodeClientSettings, "downloads.client_version_untested",
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			check := nzbfastDownloadHealthCheck{
				DownloadClientCheck: health.DownloadClientCheck{
					Name: "nzbfast", Settings: func(context.Context) error { return test.settings },
				},
				compatibility: client.CheckVersionCompatibility,
			}
			issues, err := check.Run(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			var codes []string
			for _, issue := range issues {
				if issue.Severity != health.SeverityWarning {
					t.Errorf("unexpected severity for %s: %s", issue.Code, issue.Severity)
				}
				codes = append(codes, issue.Code)
			}
			if !slices.Equal(codes, test.want) {
				t.Errorf("got issues %v, want %v", codes, test.want)
			}
		})
	}
}
