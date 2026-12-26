package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestDefaultNodeIDPersists checks the NODE_ID default: hostname plus a
// suffix kept in the state directory, the same after a restart and new for
// another state directory.
func TestDefaultNodeIDPersists(t *testing.T) {
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(t.TempDir(), "state")
	first, err := defaultNodeID(state)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(first, host+"-") || len(first) != len(host)+9 {
		t.Fatalf("node ID %q, want %s-<8 hex>", first, host)
	}
	if again, err := defaultNodeID(state); err != nil || again != first {
		t.Fatalf("restart got %q (%v), want %q", again, err, first)
	}
	if other, _ := defaultNodeID(t.TempDir()); other == first {
		t.Fatal("another state directory reused the suffix")
	}
	if err := os.WriteFile(filepath.Join(state, nodeSuffixFile), []byte("not hex"), 0o600); err != nil {
		t.Fatal(err)
	}
	if repaired, err := defaultNodeID(state); err != nil || repaired == first || !strings.HasPrefix(repaired, host+"-") {
		t.Fatalf("damaged suffix gave %q (%v)", repaired, err)
	}
}
