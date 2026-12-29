package conformance

import (
	"os"
	"path/filepath"
	"testing"
)

// TestFirstPartyPlugins replays the kit of every first-party plug-in under
// plugins/ (PLT-153).
func TestFirstPartyPlugins(t *testing.T) {
	root := filepath.Join("..", "..", "..", "..", "plugins")
	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, e := range entries {
		dir := filepath.Join(root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, "conformance", "kit.json")); err != nil {
			continue
		}
		found++
		t.Run(e.Name(), func(t *testing.T) { Run(t, dir) })
	}
	if found == 0 {
		t.Fatal("no first-party plug-in has a conformance kit")
	}
}
