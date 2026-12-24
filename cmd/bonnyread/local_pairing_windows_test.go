package main

import (
	"errors"
	"testing"

	"github.com/gpdl49/bonnyread/internal/localpeer"
)

func TestWindowsLocalPairingStartupGate(t *testing.T) {
	t.Setenv("LOCAL_PAIRING_PRINCIPALS", "")
	for _, endpoint := range []string{"default", `\\.\pipe\bonnyread-test`} {
		t.Setenv("LOCAL_ENDPOINT", endpoint)
		path, principals, err := localPairingConfig()
		if !errors.Is(err, localpeer.ErrUnsupported) || path != "" || len(principals) != 0 {
			t.Fatalf("configured endpoint %q: path=%q principals=%v err=%v", endpoint, path, principals, err)
		}
	}

	t.Setenv("LOCAL_ENDPOINT", "")
	if path, principals, err := localPairingConfig(); err != nil || path != "" || len(principals) != 0 {
		t.Fatalf("unconfigured endpoint: path=%q principals=%v err=%v", path, principals, err)
	}
}
