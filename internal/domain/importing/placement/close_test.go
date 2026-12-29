package placement

import "testing"

func TestCloseNilOrZeroRoots(t *testing.T) {
	for _, roots := range []*Roots{nil, {}} {
		if err := roots.Close(); err != nil {
			t.Fatalf("close %#v: %v", roots, err)
		}
	}
}
