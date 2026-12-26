package native

import (
	"net/url"
	"testing"
	"time"
)

func TestParseCriteria(t *testing.T) {
	c := ParseCriteria(url.Values{"t": {"tvsearch"}, "q": {" Show "}, "imdbid": {"123"}, "tvdbid": {"9"},
		"season": {"2024"}, "ep": {"03/07"}, "cat": {"5000, 5040,x"}})
	if c.Mode != "tv" || c.Text != "Show" || c.IMDB != "tt0000123" || c.TVDB != 9 || len(c.Categories) != 2 {
		t.Fatalf("criteria = %#v", c)
	}
	if at, ok := c.Daily(); !ok || !at.Equal(time.Date(2024, 3, 7, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("daily = %v %v", at, ok)
	}
	if !ParseCriteria(url.Values{"t": {"search"}, "cat": {"2000"}}).Recent() {
		t.Fatal("recent listing not recognised")
	}
	if ParseCriteria(url.Values{"t": {"caps"}}).Mode != "search" {
		t.Fatal("unknown mode not mapped to search")
	}
}

func TestAllowedHost(t *testing.T) {
	base, _ := url.Parse("https://api.example.net/")
	hosts := []string{"example.net"}
	for raw, want := range map[string]bool{
		"https://api.example.net/x":      true,
		"https://example.net/x":          true,
		"http://example.net/x":           false,
		"https://evil.example.net/x":     false,
		"https://user:p@example.net/x":   false,
		"ftp://example.net/x":            false,
		"https://example.net.evil.com/x": false,
	} {
		target, _ := url.Parse(raw)
		if got := AllowedHost(base, hosts, target); got != want {
			t.Errorf("%s: %v, want %v", raw, got, want)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if got := RetryAfter("30", now); !got.Equal(now.Add(30 * time.Second)) {
		t.Fatalf("seconds = %v", got)
	}
	if !RetryAfter("soon", now).IsZero() {
		t.Fatal("garbage parsed")
	}
}

func TestResolutionCategory(t *testing.T) {
	for in, want := range map[string]int{"1080p": 2040, "2160p": 2045, "SD": 2030, "": 2000, "Portable Device": 2000} {
		if got := ResolutionCategory(2000, in); got != want {
			t.Errorf("%q = %d, want %d", in, got, want)
		}
	}
}
