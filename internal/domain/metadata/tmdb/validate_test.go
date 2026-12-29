package tmdb

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/gpdl49/bonnyread/internal/domain/metadata"
)

func TestValidate(t *testing.T) {
	for _, test := range []struct {
		name   string
		token  string
		status int
		body   string
		want   string // "ok", "auth" or "unreachable"
	}{
		{name: "accepted", token: "candidate", status: http.StatusOK, body: `{"success":true}`, want: "ok"},
		{name: "rejected", token: "candidate", status: http.StatusUnauthorized, body: `{"success":false}`, want: "auth"},
		{name: "success false", token: "candidate", status: http.StatusOK, body: `{"success":false}`, want: "auth"},
		{name: "empty token", token: "", status: http.StatusOK, body: `{"success":true}`, want: "auth"},
		{name: "throttled", token: "candidate", status: http.StatusTooManyRequests, body: `{}`, want: "unreachable"},
		{name: "server error", token: "candidate", status: http.StatusBadGateway, body: `{}`, want: "unreachable"},
		{name: "malformed", token: "candidate", status: http.StatusOK, body: `not json`, want: "unreachable"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var calls int
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls++
				if r.URL.Path != "/3/authentication" || r.Header.Get("Authorization") != "Bearer "+test.token {
					t.Errorf("request = %s, authorization matches candidate: %v", r.URL.Path, r.Header.Get("Authorization") == "Bearer "+test.token)
				}
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(test.body))
			})
			err := client.Validate(context.Background(), test.token)
			_, auth := errors.AsType[*metadata.AuthError](err)
			switch test.want {
			case "ok":
				if err != nil {
					t.Fatalf("Validate = %v", err)
				}
			case "auth":
				if !auth {
					t.Fatalf("Validate = %v, want AuthError", err)
				}
			case "unreachable":
				if !errors.Is(err, ErrUnreachable) || auth {
					t.Fatalf("Validate = %v, want ErrUnreachable", err)
				}
			}
			if test.token == "" && calls != 0 {
				t.Fatalf("empty token contacted TMDb %d times", calls)
			}
		})
	}
}
