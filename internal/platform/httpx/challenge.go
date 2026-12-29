package httpx

import (
	"bytes"
	"io"
	"net/http"
	"strings"
)

// IsChallenge reports a Cloudflare or DDoS-Guard challenge page (PLT-123,
// ACQ-123). It peeks at up to 64 KiB of the body and puts it back, so a
// response that is not a challenge can still be read in full.
func IsChallenge(resp *http.Response) bool {
	if resp.StatusCode != http.StatusForbidden && resp.StatusCode != http.StatusServiceUnavailable {
		return false
	}
	server := strings.ToLower(resp.Header.Get("Server"))
	if !strings.Contains(server, "cloudflare") && !strings.Contains(server, "ddos-guard") {
		return false
	}
	page, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	resp.Body = struct {
		io.Reader
		io.Closer
	}{io.MultiReader(bytes.NewReader(page), resp.Body), resp.Body}
	if err != nil {
		return false
	}
	_, markup, found := strings.Cut(strings.ToLower(string(page)), "<title")
	if !found {
		return false
	}
	_, markup, found = strings.Cut(markup, ">")
	title, _, closed := strings.Cut(markup, "</title>")
	return found && closed && (strings.Contains(title, "just a moment") ||
		strings.Contains(title, "attention required") || strings.Contains(title, "ddos-guard"))
}
