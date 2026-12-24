//go:build !linux && !darwin && !windows

package localpeer

import (
	"errors"
	"net/http"
	"testing"
)

func TestLocalPairingFailsClosedWithoutOSPeerCredentials(t *testing.T) {
	endpoint, err := Listen("unused", "bonnyread", nil, http.NotFoundHandler())
	if endpoint != nil || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("unexpected local endpoint on unsupported platform: %v", err)
	}
}
