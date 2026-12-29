package breached

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gpdl49/bonnyread/internal/platform/httpx"
)

// tableSHA256 is the generator's output for the pinned source.
const tableSHA256 = "792219908384ec627fef9bda507dfdbe799b6429bfdbe7719de57de024614a5a"

func TestBundledTableIsPinnedAndSorted(t *testing.T) {
	if sum := sha256.Sum256(table); hex.EncodeToString(sum[:]) != tableSHA256 {
		t.Fatalf("breached.bin SHA-256 = %x; rebuild with scripts/fetch-breached-passwords and update NOTICE.seclists.md", sum)
	}
	if len(table)%8 != 0 || Len() != 46296 {
		t.Fatalf("table bytes %d, entries %d", len(table), Len())
	}
	for i := 1; i < Len(); i++ {
		if entry(i-1) >= entry(i) {
			t.Fatalf("table not strictly ascending at %d", i)
		}
	}
}

func TestBundledHitAndMiss(t *testing.T) {
	for _, password := range []string{"123qweasdzxc", "1qaz2wsx3edc", "q1w2e3r4t5y6"} {
		if !Bundled(password) {
			t.Errorf("Bundled(%q) = false, want true", password)
		}
	}
	for _, password := range []string{"1Qaz2wsx3edC", "fixture testing password", "a brand new passphrase", "", "short"} {
		if Bundled(password) {
			t.Errorf("Bundled(%q) = true, want false", password)
		}
	}
}

type rangeServer struct {
	mu       sync.Mutex
	requests []*http.Request
	status   int
	body     func(prefix string) string
}

func (s *rangeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	s.requests = append(s.requests, r.Clone(context.Background()))
	s.mu.Unlock()
	if s.status != 0 {
		w.WriteHeader(s.status)
		return
	}
	fmt.Fprint(w, s.body(strings.TrimPrefix(r.URL.Path, "/range/")))
}

func split(password string) (string, string) {
	sum := sha1.Sum([]byte(password))
	digest := strings.ToUpper(hex.EncodeToString(sum[:]))
	return digest[:5], digest[5:]
}

func newHIBP(t *testing.T, handler http.Handler) HIBP {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := httpx.New(HIBPPolicy(nil))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return HIBP{Client: client, BaseURL: server.URL}
}

func TestHIBPHitMissAndPrefixOnly(t *testing.T) {
	const listed = "an uncommon but pwned passphrase"
	_, listedSuffix := split(listed)
	server := &rangeServer{body: func(prefix string) string {
		// Padding rows (count 0) never count as a hit.
		return "0000000000000000000000000000000000A:0\r\n" + listedSuffix + ":42\r\n" +
			"FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF:3\r\n"
	}}
	hibp := newHIBP(t, server)
	ctx := t.Context()
	if found, err := hibp.Breached(ctx, listed); err != nil || !found {
		t.Fatalf("listed = %v, %v", found, err)
	}
	const unlisted = "a passphrase nobody has used"
	if found, err := hibp.Breached(ctx, unlisted); err != nil || found {
		t.Fatalf("unlisted = %v, %v", found, err)
	}
	if len(server.requests) != 2 {
		t.Fatalf("requests = %d", len(server.requests))
	}
	for i, password := range []string{listed, unlisted} {
		request := server.requests[i]
		prefix, suffix := split(password)
		if request.Method != http.MethodGet || request.URL.Path != "/range/"+prefix || request.URL.RawQuery != "" ||
			request.Header.Get("Add-Padding") != "true" || request.ContentLength > 0 {
			t.Fatalf("request %d = %s %s %v", i, request.Method, request.URL, request.Header)
		}
		// Neither the password, nor more of the hash than the prefix, is sent.
		var sent strings.Builder
		fmt.Fprintf(&sent, "%s %v", request.URL.RequestURI(), request.Header)
		for _, secret := range []string{password, suffix, strings.ToLower(suffix), suffix[:4], strings.ToLower(prefix + suffix[:1])} {
			if strings.Contains(strings.ToUpper(sent.String()), strings.ToUpper(secret)) {
				t.Fatalf("request %d contains %q: %s", i, secret, sent.String())
			}
		}
	}
	// The zero-count padding row with the listed suffix is not a hit.
	padded := newHIBP(t, &rangeServer{body: func(string) string { return listedSuffix + ":0\r\n" }})
	if found, err := padded.Breached(ctx, listed); err != nil || found {
		t.Fatalf("padding row = %v, %v", found, err)
	}
}

func TestHIBPFailures(t *testing.T) {
	const password = "a passphrase nobody has used"
	prefix, _ := split(password)
	ctx := t.Context()
	for name, handler := range map[string]http.Handler{
		"status":    &rangeServer{status: http.StatusServiceUnavailable},
		"malformed": &rangeServer{body: func(string) string { return "<html>not a range</html>" }},
	} {
		_, err := newHIBP(t, handler).Breached(ctx, password)
		if !errors.Is(err, ErrOnline) {
			t.Fatalf("%s: err = %v", name, err)
		}
		if strings.Contains(strings.ToUpper(err.Error()), prefix) {
			t.Fatalf("%s: error reveals the prefix: %v", name, err)
		}
	}
	server := httptest.NewServer(http.NotFoundHandler())
	server.Close()
	client, err := httpx.New(HIBPPolicy(nil))
	if err != nil {
		t.Fatal(err)
	}
	_, err = HIBP{Client: client, BaseURL: server.URL}.Breached(ctx, password)
	if !errors.Is(err, ErrOnline) || strings.Contains(err.Error(), server.URL) {
		t.Fatalf("unreachable: err = %v", err)
	}
}
