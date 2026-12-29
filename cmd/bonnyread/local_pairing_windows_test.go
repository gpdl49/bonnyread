package main

import (
	"os"
	"testing"
)

func TestWindowsLocalPairingConfig(t *testing.T) {
	t.Setenv("BONNYREAD_LOCAL_PAIRING_PRINCIPALS", "S-1-5-21-1-2-3-1001, ada")
	for _, endpoint := range []string{"default", `\\.\pipe\bonnyread-test`} {
		t.Setenv("BONNYREAD_LOCAL_ENDPOINT", endpoint)
		cfg, err := loadBootstrap(os.LookupEnv)
		if err != nil {
			t.Fatal(err)
		}
		path, principals, err := localPairingConfig(cfg)
		if err != nil || path != endpoint || len(principals) != 2 || principals[1] != "ada" {
			t.Fatalf("configured endpoint %q: path=%q principals=%v err=%v", endpoint, path, principals, err)
		}
	}

	t.Setenv("BONNYREAD_LOCAL_ENDPOINT", "")
	t.Setenv("BONNYREAD_LOCAL_PAIRING_PRINCIPALS", "")
	cfg, err := loadBootstrap(os.LookupEnv)
	if err != nil {
		t.Fatal(err)
	}
	if path, principals, err := localPairingConfig(cfg); err != nil || path != "" || len(principals) != 0 {
		t.Fatalf("unconfigured endpoint: path=%q principals=%v err=%v", path, principals, err)
	}
}
