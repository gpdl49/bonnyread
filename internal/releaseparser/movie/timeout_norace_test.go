//go:build !race

package movie

import (
	"testing"
	"time"
)

func TestProductionMatchTimeout(t *testing.T) {
	if matchTimeout != 250*time.Millisecond || extension.MatchTimeout != matchTimeout {
		t.Fatalf("production match timeout = %v, rule timeout = %v, want 250ms", matchTimeout, extension.MatchTimeout)
	}
}
