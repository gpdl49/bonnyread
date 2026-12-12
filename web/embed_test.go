//go:build webui

package web

import (
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestEmbeddedBrowserBase(t *testing.T) {
	for _, base := range []string{"", "/media/bonnyread"} {
		t.Run(base, func(t *testing.T) {
			handler, err := Handler(base)
			if err != nil {
				t.Fatal(err)
			}
			shell := httptest.NewRecorder()
			handler.ServeHTTP(shell, httptest.NewRequest(http.MethodGet, "/", nil))
			if shell.Code != 200 || strings.Contains(shell.Body.String(), "__BONNYREAD_BASE_PATH__") {
				t.Fatalf("browser shell has status %d or an unresolved mount path", shell.Code)
			}
			hrefs := regexp.MustCompile(`href="([^"]+_app/immutable/[^"]+)"`).FindAllStringSubmatch(shell.Body.String(), -1)
			if len(hrefs) == 0 {
				t.Fatal("browser shell did not load any assets")
			}
			for _, match := range hrefs {
				if !strings.HasPrefix(match[1], base+"/_app/immutable/") {
					t.Fatalf("asset outside mount path: %s", match[1])
				}
				asset := httptest.NewRecorder()
				handler.ServeHTTP(asset, httptest.NewRequest(http.MethodGet, strings.TrimPrefix(match[1], base), nil))
				if asset.Code != 200 || asset.Body.Len() == 0 {
					t.Fatalf("asset response = %d", asset.Code)
				}
			}
		})
	}
}
