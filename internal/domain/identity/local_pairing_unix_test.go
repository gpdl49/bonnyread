//go:build linux || darwin

package identity

import (
	"sync"
	"testing"
	"time"
)

func TestLocalPairingAuthorizationBindingAndExpiry(t *testing.T) {
	var state localPairingState
	now := time.Now()
	device := LocalDevice{Name: "test-device"}
	pair, err := state.begin("peer-a", device, now)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		subject string
		device  LocalDevice
		now     time.Time
	}{
		{"peer-b", device, now},
		{"peer-a", LocalDevice{Name: "other"}, now},
		{"peer-a", device, now.Add(localPairingLifetime)},
	} {
		if _, err := state.claim(pair.PairingID, tc.subject, tc.device, tc.now); err == nil {
			t.Fatal("accepted authorization with a mismatched peer, device or time")
		}
	}
	var wait sync.WaitGroup
	results := make(chan error, 16)
	for range cap(results) {
		wait.Go(func() {
			_, err := state.claim(pair.PairingID, "peer-a", device, now.Add(localPairingLifetime-time.Nanosecond))
			results <- err
		})
	}
	wait.Wait()
	close(results)
	claims := 0
	for err := range results {
		if err == nil {
			claims++
		}
	}
	if claims != 1 {
		t.Fatalf("authorization was consumed %d times", claims)
	}
}
