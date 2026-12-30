package app

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/logging"
)

func TestOIDCExchangeFailureLogging(t *testing.T) {
	const code = "fixture-authorization-code"
	const opaqueToken = "fixture-opaque-token"
	var tokenRequested atomic.Bool
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		origin := "http://" + r.Host
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer": origin, "authorization_endpoint": origin + "/authorize",
				"token_endpoint": origin + "/token", "jwks_uri": origin + "/jwks",
			})
		case "/token":
			_, secret, ok := r.BasicAuth()
			if !ok || secret != oidcClientSecret || r.ParseForm() != nil || r.PostForm.Get("code") != code {
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			tokenRequested.Store(true)
			w.WriteHeader(http.StatusBadRequest)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"error":             "invalid_grant",
				"error_description": "provider echoed " + secret + " " + code + " " + opaqueToken,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	h := openIdentityApp(t, nil)
	owner := h.login()
	h.expect(h.send(http.MethodPost, "/api/v1/auth/oidc-providers",
		oidcProviderBody("corp", upstream.URL, nil), cookieCredential(owner)), http.StatusCreated, "")
	start := h.send(http.MethodGet, "/api/v1/auth/oidc/corp/start", "", credential{})
	if start.Code != http.StatusFound || len(start.Result().Cookies()) != 1 {
		t.Fatal("OIDC start did not issue a state cookie")
	}
	authorize, err := url.Parse(start.Header().Get("Location"))
	if err != nil || authorize.Query().Get("state") == "" {
		t.Fatal("OIDC start did not issue an authorization request")
	}

	var out bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(logging.New(&out, false, "oidc-fixture", nil))
	defer slog.SetDefault(previous)
	query := url.Values{"code": {code}, "state": authorize.Query()["state"]}
	result := h.oidcCallback("/api/v1/auth/oidc/corp/callback?"+query.Encode(), start.Result().Cookies()[0])
	h.expectSignInError(result, "invalid_credentials")
	if !tokenRequested.Load() {
		t.Fatal("callback did not reach the token endpoint")
	}
	logs := out.String()
	for _, secret := range []string{oidcClientSecret, code, opaqueToken} {
		if strings.Contains(logs, secret) {
			t.Fatal("OIDC provider credential was logged")
		}
	}
	for line := range strings.SplitSeq(logs, "\n") {
		var record struct {
			Msg   string `json:"msg"`
			Error string `json:"error"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Msg == "OIDC code exchange failed" {
			if record.Error != "oidc: invalid token: token endpoint returned HTTP 400 (invalid_grant)" {
				t.Fatal("OIDC exchange log lost the error class, HTTP status or OAuth error code")
			}
			return
		}
	}
	t.Fatal("OIDC exchange failure was not logged")
}
