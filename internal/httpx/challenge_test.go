package httpx

import (
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestIsChallengeKeepsBody(t *testing.T) {
	response := func(status int, server, body string) *http.Response {
		return &http.Response{StatusCode: status, Header: http.Header{"Server": {server}}, Body: io.NopCloser(strings.NewReader(body))}
	}
	if !IsChallenge(response(403, "cloudflare", "<html><title>Just a moment...</title>")) {
		t.Fatal("Cloudflare challenge not detected")
	}
	if !IsChallenge(response(503, "ddos-guard", "<title>DDoS-Guard</title>")) {
		t.Fatal("DDoS-Guard challenge not detected")
	}
	plain := response(403, "cloudflare", "<title>Forbidden</title>denied")
	if IsChallenge(plain) {
		t.Fatal("plain 403 classified as a challenge")
	}
	if body, _ := io.ReadAll(plain.Body); string(body) != "<title>Forbidden</title>denied" {
		t.Fatalf("body after classification: %q", body)
	}
	if IsChallenge(response(200, "cloudflare", "<title>Just a moment</title>")) {
		t.Fatal("200 classified as a challenge")
	}
}
