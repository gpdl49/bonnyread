//go:build !wasip1

package guest

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func stubHost(t *testing.T, fn func(name string, request []byte) ([]byte, bool)) {
	t.Helper()
	HostStub = fn
	t.Cleanup(func() { HostStub, pendingStub = nil, nil })
}

func TestHostCallRoundTrip(t *testing.T) {
	var gotName, gotRequest string
	stubHost(t, func(name string, request []byte) ([]byte, bool) {
		gotName, gotRequest = name, string(request)
		return []byte(`{"found":true,"value":"dmFsdWU="}`), false
	})
	value, ok, err := KVGet("key")
	if err != nil || !ok || string(value) != "value" {
		t.Fatalf("KVGet: %q %v %v", value, ok, err)
	}
	if gotName != "kv_get" || gotRequest != `{"key":"key"}` {
		t.Fatalf("request %s %s", gotName, gotRequest)
	}
}

func TestHostCallError(t *testing.T) {
	stubHost(t, func(string, []byte) ([]byte, bool) { return []byte("host function not granted"), true })
	err := KVPut("k", []byte("v"), time.Minute)
	var hostErr *HostError
	if !errors.As(err, &hostErr) || hostErr.Function != "kv_put" || hostErr.Message != "host function not granted" {
		t.Fatalf("want HostError, got %v", err)
	}
}

func TestHostCallLargeResponseUsesResultTake(t *testing.T) {
	calls := 0
	big := `{"output":"` + strings.Repeat("x", len(scratch)*2) + `"}`
	stubHost(t, func(string, []byte) ([]byte, bool) { calls++; return []byte(big), false })
	out, err := RegexReplace("a", "b", "c")
	if err != nil || len(out) != len(scratch)*2 {
		t.Fatalf("large response: %d %v", len(out), err)
	}
	if calls != 1 {
		t.Fatalf("host operation ran %d times, want 1", calls)
	}
}
