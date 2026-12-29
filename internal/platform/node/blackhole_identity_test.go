package node

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRegistryBlackholeOwner(t *testing.T) {
	state := t.TempDir()
	first, err := BlackholeOwner(state, "node-a")
	if err != nil || !first.Valid() {
		t.Fatalf("owner = %+v, %v", first, err)
	}
	if again, err := BlackholeOwner(state, "node-a"); err != nil || again != first {
		t.Fatalf("not stable across restarts: %+v, %v", again, err)
	}
	if other, err := BlackholeOwner(state, "node-b"); err != nil || other.Node == first.Node || other.Namespace != first.Namespace {
		t.Fatalf("another node ID = %+v, %v", other, err)
	}
	if fresh, err := BlackholeOwner(t.TempDir(), "node-a"); err != nil || fresh.Node != first.Node || fresh.Namespace == first.Namespace {
		t.Fatalf("a new state directory = %+v, %v", fresh, err)
	}
	broken := t.TempDir()
	if err := os.WriteFile(filepath.Join(broken, blackholeNamespaceFile), []byte("not a uuid\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := BlackholeOwner(broken, "node-a"); err == nil {
		t.Fatal("accepted a corrupt namespace file")
	}
}
