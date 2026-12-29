package torrentclients

import (
	"fmt"
	"maps"
	"slices"
	"testing"
)

const (
	auth204       = "native rejected a 204 login with a session cookie"
	authBlocked   = "native authentication blocked the probe"
	emptyBasePath = "native rejected the empty base path of a paused multi-file torrent"
)

func addOutcome(attempts, accepted int32, failed, present bool) string {
	if attempts == 1 && accepted == 1 && failed && present {
		return ""
	}
	return fmt.Sprintf("add attempts=%d accepted replies=%d caller returned error=%t hash and path observed=%t", attempts, accepted, failed, present)
}

func recordedFindings(target string) map[string]string {
	switch target {
	case "qbit4":
		replay := addOutcome(2, 1, true, true)
		return map[string]string{
			"TestLive/native/lost-add-auth-response":  replay,
			"TestLive/library/lost-add-auth-response": replay,
		}
	case "qbit5":
		return map[string]string{
			"TestLive":                                auth204,
			"TestLive/native/lifecycle":               authBlocked,
			"TestLive/native/lost-add":                authBlocked,
			"TestLive/native/lost-add-auth-response":  authBlocked,
			"TestLive/library/lost-add-auth-response": addOutcome(2, 1, true, true),
		}
	case "transmission":
		return map[string]string{
			"TestLive/library/lost-add-auth-response": addOutcome(2, 1, false, true),
		}
	case "rtorrent":
		return map[string]string{"TestLive/native/lifecycle/observe": emptyBasePath}
	default:
		return nil
	}
}

type qualification struct {
	expected map[string]string
	seen     map[string]bool
}

func newQualification(t *testing.T, target string) *qualification {
	t.Helper()
	q := &qualification{recordedFindings(target), make(map[string]bool)}
	t.Logf("Recorded findings for %s (%d)", target, len(q.expected))
	for _, name := range slices.Sorted(maps.Keys(q.expected)) {
		t.Logf("  %s — %s", name, q.expected[name])
	}
	t.Cleanup(func() {
		for _, name := range slices.Sorted(maps.Keys(q.expected)) {
			if !q.seen[name] {
				t.Errorf("recorded probe did not run: %s", name)
			}
		}
	})
	return q
}

func (q *qualification) check(t *testing.T, got string) {
	t.Helper()
	name := t.Name()
	q.seen[name] = true
	want := q.expected[name]
	if got != want {
		t.Errorf("qualification changed: got %q, expected %q (empty means pass)", got, want)
	} else if got != "" {
		t.Logf("EXPECTED FINDING: %s", got)
	}
}
