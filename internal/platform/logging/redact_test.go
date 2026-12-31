package logging

import (
	"strings"
	"testing"
)

func TestScrubSessionCookieNames(t *testing.T) {
	for _, name := range []string{"__Host-br_session", "br_session", "bonnyread_session"} {
		if !sensitiveKey(name) {
			t.Errorf("structured field %s is not sensitive", name)
		}
		for _, input := range []string{
			name + "=fixture-secret",
			"https://bonnyread.example/?public=1&" + name + "=fixture-secret",
			"Cookie: " + name + "=fixture-secret",
			"Set-Cookie: " + name + "=fixture-secret; Path=/",
		} {
			if got := Scrub(input); strings.Contains(got, "fixture-secret") {
				t.Errorf("failed to redact %s", name)
			}
		}
	}
}
