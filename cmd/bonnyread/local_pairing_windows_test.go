package main

import (
	"testing"
)

func TestWindowsLocalPairingConfig(t *testing.T) {
	t.Setenv("LOCAL_PAIRING_PRINCIPALS", "S-1-5-21-1-2-3-1001, ada")
	for _, endpoint := range []string{"default", `\\.\pipe\bonnyread-test`} {
		t.Setenv("LOCAL_ENDPOINT", endpoint)
		path, principals, err := localPairingConfig()
		if err != nil || path != endpoint || len(principals) != 2 || principals[1] != "ada" {
			t.Fatalf("configured endpoint %q: path=%q principals=%v err=%v", endpoint, path, principals, err)
		}
	}

	t.Setenv("LOCAL_ENDPOINT", "")
	t.Setenv("LOCAL_PAIRING_PRINCIPALS", "")
	if path, principals, err := localPairingConfig(); err != nil || path != "" || len(principals) != 0 {
		t.Fatalf("unconfigured endpoint: path=%q principals=%v err=%v", path, principals, err)
	}
}
